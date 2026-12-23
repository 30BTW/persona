package persona.spacepro.state

import java.io.IOException
import java.time.Instant
import java.util.concurrent.atomic.AtomicBoolean
import kotlin.coroutines.CoroutineContext
import kotlin.coroutines.EmptyCoroutineContext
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
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.isActive
import kotlinx.coroutines.job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.SerializationException
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import okhttp3.Call
import okhttp3.Callback
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.Request
import okhttp3.RequestBody.Companion.toRequestBody
import okhttp3.Response
import persona.core.contracts.JsonCodec
import persona.core.contracts.api.CatalogExtension
import persona.core.contracts.api.ExtensionCatalog
import persona.core.contracts.api.ExtensionDependency
import persona.core.contracts.api.ExtensionDependent
import persona.core.contracts.api.ExtensionDetail
import persona.core.contracts.api.ExtensionFailedMember
import persona.core.contracts.api.ExtensionHasDependents
import persona.core.contracts.api.ExtensionManagement
import persona.core.contracts.api.ExtensionMarket
import persona.core.contracts.api.ExtensionOperation
import persona.core.contracts.api.ExtensionPartialUninstall
import persona.core.contracts.api.ExtensionPermission
import persona.core.contracts.api.ExtensionPreview
import persona.core.contracts.api.ExtensionRemoval
import persona.core.contracts.api.HubExtension
import persona.core.contracts.api.MarketSignature
import persona.core.contracts.api.PreviewManifest
import persona.core.contracts.api.RequestManager
import persona.core.demo.DemoHub
import persona.core.domain.ShareRedact
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.core.hub.OkHttpHubConnection

/**
 * Pure Kotlin helpers and Demo parity fixtures for Wave 34 Native Extension Markets,
 * Catalog Discovery, Consent Install/Upgrade, Stepped Operations, and Safe Uninstall.
 */
object SpatialExtensionMarketsModel {
    enum class CatalogStanding { Available, Installed, Upgradable, InstalledElsewhere, Unavailable }

    enum class CatalogAction { Install, Upgrade, Uninstall }

    private val ISO_DATE_TIME = Regex("""^(\d{4}-\d{2}-\d{2})T(\d{2}:\d{2})""")

    fun standing(ext: CatalogExtension): CatalogStanding = when {
        ext.upgradable && ext.problem.isNullOrBlank() -> CatalogStanding.Upgradable
        !ext.installed.isNullOrBlank() && (ext.fromThisMarket || ext.installedSource == "installed") -> CatalogStanding.Installed
        !ext.installed.isNullOrBlank() -> CatalogStanding.InstalledElsewhere
        !ext.problem.isNullOrBlank() -> CatalogStanding.Unavailable
        else -> CatalogStanding.Available
    }

    fun actions(ext: CatalogExtension, canInstall: Boolean): List<CatalogAction> {
        if (!canInstall) return emptyList()
        return buildList {
            val usable = ext.problem.isNullOrBlank()
            if (usable && ext.installed.isNullOrBlank()) add(CatalogAction.Install)
            if (usable && ext.upgradable) add(CatalogAction.Upgrade)
            if (!ext.installed.isNullOrBlank() && ext.fromThisMarket) add(CatalogAction.Uninstall)
        }
    }

    /** Authoritative installed extension ID for upgrade/uninstall actions (accounts for declared renames via `rename_from`). */
    fun installedExtensionId(ext: CatalogExtension): String =
        ext.renameFrom?.trim()?.takeIf(String::isNotEmpty) ?: ext.id

    fun asksForMorePermissions(preview: ExtensionPreview): Boolean =
        preview.upgrade && (preview.morePermissions || !preview.addedPermissions.isNullOrEmpty())

    fun canConfirmPreview(preview: ExtensionPreview, now: Instant = Instant.now()): Boolean =
        preview.canConfirm(now)

    fun isPreviewExpired(preview: ExtensionPreview, now: Instant = Instant.now()): Boolean =
        preview.expired(now)

    fun isGitHubMarket(spec: String): Boolean =
        spec.trim().startsWith("github:", ignoreCase = true)

    fun formatFetchedAt(iso: String?): String? =
        iso?.let { ISO_DATE_TIME.find(it) }?.let { "${it.groupValues[1]} ${it.groupValues[2]}" }

    fun redactError(err: Throwable, languageTag: String): String {
        val raw = SpatialErrorFormatting.formatUserFacingError(err, languageTag)
        val redacted = ShareRedact.stripHubCredentialsInText(raw).trim()
        return SpatialKnowledgeWriteModel.truncateSurrogateSafe(redacted, 320)
    }

    /** Representative Demo markets covering signed official and unsigned GitHub community indexes. */
    fun demoMarkets(): List<ExtensionMarket> = listOf(
        ExtensionMarket(
            id = "official",
            spec = "official",
            name = "Official Extensions",
            description = "Curated Persona server connectors, knowledge bridges, and spatial tools.",
            hasToken = false,
            extensions = 4,
            fetchedAt = "2026-12-20T09:00:00Z",
            signature = MarketSignature(state = "signed", keyId = "persona-official-2026"),
            official = true,
        ),
        ExtensionMarket(
            id = "community",
            spec = "github:persona-community/spatial-extensions",
            name = "Community Spatial Pack",
            description = "Community-maintained workflow bridges and workspace utilities.",
            hasToken = false,
            extensions = 1,
            fetchedAt = "2026-12-20T08:40:00Z",
            signature = MarketSignature(state = "unsigned"),
            official = false,
        ),
    )

    /** Representative Demo catalog items covering Available, Upgradable, Installed, Bundled, and Unavailable standings. */
    fun demoCatalogExtensions(installedById: Map<String, HubExtension>): List<CatalogExtension> {
        val feishuInstalled = installedById["feishu-connector"]
        val githubInstalled = installedById["github-connector"]
        val linearInstalled = installedById["linear-sync"]
        val notionInstalled = installedById["notion-bridge"]
        return listOf(
            CatalogExtension(
                market = "official",
                marketName = "Official Extensions",
                id = "feishu-connector",
                name = feishuInstalled?.name?.ifBlank { null } ?: "Feishu Connector",
                version = "2.2.0",
                description = "Bridges team inbox messages, calendar summaries, and review threads.",
                publisher = "Persona Official",
                tags = listOf("connectors", "inbox", "calendar"),
                permissions = listOf(
                    ExtensionPermission("inbox.write", "Deliver inbox items", "Publishes incoming messages into your Persona Inbox."),
                    ExtensionPermission("calendar.read", "Read calendar events", "Reads upcoming meetings for daily spatial summaries."),
                ),
                installed = feishuInstalled?.version,
                installedSource = feishuInstalled?.source,
                fromThisMarket = feishuInstalled != null,
                upgradable = feishuInstalled != null && feishuInstalled.version != "2.2.0",
            ),
            CatalogExtension(
                market = "official",
                marketName = "Official Extensions",
                id = "linear-sync",
                name = "Linear Issue Bridge",
                version = "1.1.0",
                description = "Syncs assigned Linear cycles and issue updates directly into Persona To-dos.",
                publisher = "Persona Official",
                tags = listOf("todos", "issues"),
                permissions = listOf(
                    ExtensionPermission("todos.write", "Create & update tasks", "Turns assigned Linear issues into actionable To-dos."),
                    ExtensionPermission("network.egress", "Outbound HTTPS", "Connects to api.linear.app."),
                ),
                installed = linearInstalled?.version,
                installedSource = linearInstalled?.source,
                fromThisMarket = linearInstalled != null,
                upgradable = false,
            ),
            CatalogExtension(
                market = "official",
                marketName = "Official Extensions",
                id = "github-connector",
                name = githubInstalled?.name?.ifBlank { null } ?: "GitHub Review Sync",
                version = "1.2.0",
                description = "Monitors pull requests, CI checks, and review threads across your repositories.",
                publisher = "Persona Official",
                tags = listOf("connectors", "git"),
                permissions = listOf(
                    ExtensionPermission("github.read", "Read pull requests & checks", "Tracks CI status and review comments."),
                ),
                installed = githubInstalled?.version,
                installedSource = githubInstalled?.source,
                fromThisMarket = githubInstalled != null,
                upgradable = false,
            ),
            CatalogExtension(
                market = "community",
                marketName = "Community Spatial Pack",
                id = "notion-bridge",
                name = "Notion Workspace Bridge",
                version = "0.9.0",
                description = "Indexes selected Notion databases into the Persona Knowledge workbench.",
                publisher = "Community",
                tags = listOf("knowledge", "docs"),
                permissions = listOf(
                    ExtensionPermission("kb.write", "Write knowledge docs", "Creates and updates Docs entries from Notion pages."),
                ),
                installed = notionInstalled?.version,
                installedSource = notionInstalled?.source,
                fromThisMarket = notionInstalled != null,
                upgradable = false,
            ),
            CatalogExtension(
                market = "official",
                marketName = "Official Extensions",
                id = "windows-gpu-bridge",
                name = "Windows GPU Telemetry",
                version = "0.5.0",
                description = "Streams DirectX and NVIDIA telemetry counters from Windows workstations.",
                publisher = "Persona Official",
                tags = listOf("telemetry", "windows"),
                problem = "No package available for this Persona server platform (linux-arm64).",
            ),
        )
    }

    fun demoPreview(ext: CatalogExtension, upgradeOf: String?, now: Instant): ExtensionPreview {
        val isUpgrade = upgradeOf != null || ext.upgradable
        val added = if (isUpgrade && ext.id == "feishu-connector") {
            listOf(
                ExtensionPermission(
                    key = "calendar.read",
                    title = "Read calendar events",
                    detail = "Added in v2.2.0 for daily spatial meeting briefings.",
                ),
            )
        } else {
            null
        }
        val bundle = if (ext.id == "notion-bridge") {
            listOf(
                ExtensionPreview(
                    previewId = "demo-prev-dep-markdown-utils",
                    manifest = PreviewManifest(id = "markdown-utils", name = "Markdown Parser Utils", version = "1.0.2"),
                    permissionsDigest = "sha256:demo-dep-digest",
                    expiresAt = now.plusSeconds(600L).toString(),
                ),
            )
        } else {
            emptyList()
        }
        val depends = if (ext.id == "notion-bridge") {
            listOf(ExtensionDependency(id = "markdown-utils", name = "Markdown Parser Utils", version = "1.0.2", state = "missing"))
        } else {
            emptyList()
        }
        return ExtensionPreview(
            previewId = "demo-prev-${ext.id}-${ext.version}",
            manifest = PreviewManifest(
                id = ext.id,
                name = ext.name,
                version = ext.version,
                description = ext.description,
                publisher = ext.publisher,
            ),
            permissions = ext.permissions,
            permissionsDigest = "sha256:demo-${ext.id}-${ext.version}",
            expiresAt = now.plusSeconds(600L).toString(),
            upgrade = isUpgrade,
            from = ext.installed,
            morePermissions = !added.isNullOrEmpty(),
            addedPermissions = added,
            market = ext.market,
            depends = depends,
            bundle = bundle,
        )
    }
}

/**
 * Coordinates Wave 34 Native Extension Markets, Catalog Discovery, Permission-Consent Install/Upgrade,
 * Stepped Operation Polling/Retry/Cancel, and Safe Market Uninstall with strict `hubGen`/connection/seq
 * fencing, `finally` lock releases, and stateful Demo mode parity.
 */
internal class SpatialExtensionMarketsCoordinator(
    private val hubStorageLock: Any,
    private val state: MutableStateFlow<SpatialUiState>,
    private val defaultScope: CoroutineScope,
    private val currentGenLocked: () -> Long,
    private val activeScopeLocked: () -> CoroutineScope?,
    private val activeLiveConnectionLocked: () -> OkHttpHubConnection?,
    private val activeDemoHubLocked: () -> DemoHub?,
    private val activeExtensionManagementLocked: () -> ExtensionManagement?,
    private val onExtensionsChanged: (Long) -> Unit = {},
    private val onExtensionMutated: (Long, String) -> Unit = { _, _ -> },
    private val onExtensionMutatedForOwner: ((Long, String, String?) -> Unit)? = null,
    private val onExtensionDetailNeedsReload: ((Long, String, String?) -> Unit)? = null,
    private val onInvalidateOwnerlessSelectedDetailLocked: ((Long) -> Boolean)? = null,
    private val onExtensionRowMutatedLocked: (Long) -> Unit = {},
    private val onExtensionUninstalled: (Long, String) -> Unit = { _, _ -> },
    private val onExtensionUninstalledForOwner: ((Long, String, String?) -> Unit)? = null,
    private val apiProvider: ((Long) -> ExtensionManagement?)? = null,
    private val nowProvider: () -> Instant = Instant::now,
    private val pollIntervalMs: Long = 500L,
    private val searchDebounceMs: Long = 220L,
    private val maxOpPolls: Int = MAX_OP_POLLS,
    private val defaultManagerDiscovery: SpatialDefaultManagerDiscovery? = null,
    private val activeTokenLocked: () -> String? = { null },
    private val activeHubUrlLocked: () -> String? = { null },
) {
    @Volatile
    internal var discoverDefaultManagerOverrideForTest: (suspend (Long) -> String?)? = null
    @Volatile
    internal var onBeforeUninstallEnqueueForTest: (() -> Unit)? = null

    private var catalogJob: Job? = null
    private var catalogSeq: Long = 0L
    private var catalogRequireLegacy: Boolean = false
    private var marketActionJob: Job? = null
    private var marketActionSeq: Long = 0L
    private var marketActionRequireLegacy: Boolean = false
    private var marketActionCanceledByConcreteSeq: Long = 0L
    private var previewOpJob: Job? = null
    private var previewOpSeq: Long = 0L
    private var previewOpRequireLegacy: Boolean = false
    private var activeOperationIsLegacy: Boolean = false
    // R50-P2-7: Sequence of an active `POST /agree` or `POST /retry` call; cleared the instant polling starts so
    // reconnect replaces post-consent `Running` polls even while `committingPreview` remains true!
    private var agreeOrRetryPostInFlightSeq: Long = 0L
    private var previewOpCanceledByConcreteSeq: Long = 0L
    // R43-P2-2 / R46-P2-6: Track the source failed operation ID (and any suppressed server-pushed `Failed` update)
    // while POST /retry is in flight so Go's pre-return `Failed` push never cancels the retry handoff, yet a
    // competing retry's `409 not_retryable` failure disables retry cleanly!
    private var retryingSourceOpId: String? = null
    private var retryingSourceOpSeq: Long = 0L
    private var retryingSourceSupersededOp: ExtensionOperation? = null
    private var uninstallJob: Job? = null
    private var uninstallSeq: Long = 0L
    // R59-P1-3: Monotonic preview consent token rotated on every newly rendered preview so a stale captured
    // confirmation callback can NEVER authorize a replacement install/upgrade preview!
    private var previewConsentSeq: Long = 0L
    // R57-P1-2: Monotonic uninstall prompt token; rotated on every newly opened prompt and on cascade stage transition
    // so captured UI callbacks from a superseded prompt can NEVER authorize a replacement prompt!
    private var uninstallPromptSeq: Long = 0L
    // R55-P1-2: Sequence of the uninstall operation that actually entered wire dispatch; distinct from `uninstallSeq`
    // while a confirmed uninstall is still queued/discovering before DELETE dispatch so matching upgrades invalidate it!
    private var uninstallDispatchedSeq: Long = 0L
    // R57-P1-1 / R58-F10 / R60-P2-9: Dispatched uninstall sequences matched by a subsequent non-uninstall
    // install/upgrade of the target itself (kept strictly distinct from [packMemberDriftedUninstallSeqs] so member
    // drift invalidates retry/cascade consent WITHOUT suppressing genuine HTTP 200 pack target eviction/warnings!).
    private val supersededUninstallSeqs = HashSet<Long>()
    private val supersededInstallEpochByUninstallSeq = HashMap<Long, Long>()
    private val canonicalRevertedObsSeqByUninstallSeq = HashMap<Long, Long>()
    // R76-P2-2: Bounded per-`(owner, extensionId)` canonical-revert observation watermark that survives
    // local HTTP completion so a delayed pre-revert `Running -> Succeeded` spanning HTTP completion
    // cannot evict the restored extension!
    private val latestCanonicalRevertObsSeqByExt = LinkedHashMap<Pair<String?, String>, Long>()
    private val packMemberDriftedUninstallSeqs = HashSet<Long>()
    // R75-P2-2 / R76-P2-3 / R76-P2-4 / R77-P2-2: Bounded dedup set of already-processed terminal remote
    // uninstall operation IDs `(owner, opId)` plus unbounded-while-active `inFlightAmbiguousVerifyOpIds`
    // so replayed terminal WS events can never bypass an in-flight GET verification even after 64+ other
    // terminal uninstalls flush the LRU!
    private val handledRemoteUninstallOpIds = LinkedHashMap<Pair<String?, String>, Unit>()
    private val inFlightAmbiguousVerifyOpIds = HashSet<Pair<String?, String>>()
    // R58-F10: Dispatched uninstall sequences whose OWN matching remote uninstall WS Succeeded arrived BEFORE HTTP
    // finished. Kept strictly distinct from [supersededUninstallSeqs] so WS-first uninstall deduplicates eviction
    // separately from user feedback and preserves actionable cleanup warnings exactly once!
    private val wsObservedUninstallSeqs = HashSet<Long>()
    private val wsObservedUninstallRemovedIdsBySeq = HashMap<Long, Set<String>>()
    private val wsObservedUninstallWarningsBySeq = HashMap<Long, List<String>>()
    // R72-P2-1: Bounded per-sequence set of IDs whose uninstall notification has already been emitted
    // (survives `cleanupUninstallSeqTrackingLocked` so a delayed ambiguous GET 404 arriving AFTER HTTP
    // completion never duplicates `notifyExtensionUninstalled`).
    private val notifiedRemovedIdsBySeq = LinkedHashMap<Long, MutableSet<String>>()
    // R73-P2-1 / R73-P2-3: Validated dispatch-time primary IDs (including canonical rename targets) per
    // active uninstall sequence so mid-flight alias pruning or canonical WS-first events still match!
    private val activeUninstallPrimaryIdsBySeq = HashMap<Long, Set<String>>()
    // R64-P2-2 / R65-P2-2 / R68-P2-1: Bounded outcome markers for recently finished local DELETE sequences so
    // late owner-pinned presence GET verification never attaches stale warnings to HTTP 200/403/4xx outcomes
    // while reconciling HTTP 404, retryable 5xx/transport failures, or canceled exits (even after prompt dismissal)!
    private val definitiveRejectedUninstallSeqs = ArrayDeque<Long>()
    private val unverifiedEndedUninstallSeqs = ArrayDeque<Long>()
    // R67-P2-1: Tracks the exact error feedback object published by a failed uninstall sequence so delayed
    // verification GET 404 for that SAME sequence can replace its stale HTTP 500/404 failure with Uninstalled
    // (or clear it alongside cleanup warnings) without ever clobbering unrelated feedback!
    private var uninstallFailureFeedbackOwner: Pair<Long, SpatialMarketFeedback>? = null
    // R59-P2-8 / R60-P2-11 / R61-P2-9: Bounded start watermarks of observed remote operations, in-flight &
    // recently completed local uninstalls (with TTL & one-shot consumption), and non-uninstall timestamps so
    // delayed WS uninstall Succeeded events can NEVER evict a newer replacement installation while never
    // suppressing legitimate subsequent removals!
    private data class ObservedOperationStart(
        val nonUninstallEpoch: Long,
        val positiveObsSeq: Long,
        val startedAtIso: String?,
    )
    private data class CompletedLocalUninstall(
        val startNonUninstallEpoch: Long,
        val completedObsSeq: Long,
        val recordedAtMs: Long,
    )
    private val observedOperationStartByKey = LinkedHashMap<Pair<String?, String>, ObservedOperationStart>()
    private val activeLocalUninstallStartBySeq = HashMap<Long, Pair<Long, Long>>()
    private val recentCompletedLocalUninstalls = LinkedHashMap<Pair<String?, String>, CompletedLocalUninstall>()
    private val lastNonUninstallTimestampByExt = LinkedHashMap<Pair<String?, String>, java.time.Instant>()
    private val lastNonUninstallTimestampEpochByExt = LinkedHashMap<Pair<String?, String>, Long>()
    // R61-P2-1: Track the latest observed consent previewId for the active operation `(opId to previewId)` so
    // inconsistent nested payloads, ID-less pushes, and lagging recovery GETs can NEVER publish an obsolete preview!
    private var latestObservedConsentPreviewId: Pair<String, String>? = null

    /** R60-P2-10: Structured outcome returned by [onExtensionOperationEvent] so Governance shares supersession decisions. */
    data class SpatialMarketOperationEventResult(
        val uninstallEvictionSuperseded: Boolean = false,
    )

    @androidx.annotation.VisibleForTesting
    internal var onBeforeConfirmEnqueueForTest: (() -> Unit)? = null
    private var uninstallRequireLegacy: Boolean = false
    private var uninstallCanceledByConcreteSeq: Long = 0L
    // R55-P1-2 / R58-F3: Monotonic watermark of completed non-uninstall install/upgrade operations per `(owner, id)`
    // plus per-owner `(nonUninstallEpoch, positiveObsSeq)` marks so bundled pack reinstalls can incorporate
    // post-install positive observations and owner-pinned GET verification before destructive member eviction!
    private data class OwnerNonUninstallMark(
        val owner: String?,
        val nonUninstallEpoch: Long,
        val positiveObsSeq: Long,
    )
    private var nonUninstallCompletionEpochSeq: Long = 0L
    private val lastNonUninstallCompletedSeqByExt = LinkedHashMap<Pair<String?, String>, Long>()
    private val ownerNonUninstallMarks = ArrayList<OwnerNonUninstallMark>()
    // R56-P1-2 / R56-P1-5 / R56-P2-4: Track actual socket reconnect epoch & ready socket generation independently of
    // ordinary ManagersEvent notifications so reconnect invalidates undispatched uninstall consent (including concrete
    // detail prompts!) and binds live DELETE to the originating ready socket & route!
    private var reconnectEpoch: Long = 0L
    private var readySocketGen: Long? = null
    private var uninstallPackProbeJob: Job? = null
    private var uninstallPackProbeSeq: Long = 0L
    // R51-P1-3 / R52-P2-3: Monotonic positive extension observation sequence aligned with `defaultManagerDiscovery`'s
    // fetch-start observation sequence so ONLY listings started AFTER an uninstall pack probe (or post-probe
    // install/upgrade events) can fence a delayed pre-install pack-probe 404!
    private var positiveExtensionObsSeq: Long = 0L
    private val latestPositiveObsSeqByExt = LinkedHashMap<Pair<String?, String>, Long>()
    // R48-P2-1: Track first concrete manager observation per hubGen so `marketOwnerEpoch` advances on legacy->concrete
    // transition even when Market has not loaded a catalog yet, rejecting stale detail Upgrade/Uninstall callbacks!
    private var concreteObservedHubGen: Long = -1L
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

    private fun nextPositiveObsSeqLocked(hubGen: Long): Long {
        val shared = defaultManagerDiscovery?.nextLiveObservationSeqLocked(hubGen) ?: 0L
        positiveExtensionObsSeq = maxOf(positiveExtensionObsSeq + 1L, shared)
        return positiveExtensionObsSeq
    }

    private fun recordPositiveExtensionObservationLocked(
        hubGen: Long,
        owner: String?,
        extensionId: String,
        explicitSeq: Long? = null,
    ) {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val seq = if (explicitSeq != null && explicitSeq > 0L) {
            positiveExtensionObsSeq = maxOf(positiveExtensionObsSeq, explicitSeq)
            explicitSeq
        } else {
            nextPositiveObsSeqLocked(hubGen)
        }
        val exactKey = normOwner to cleanId
        putBoundedLocked(
            latestPositiveObsSeqByExt,
            exactKey,
            maxOf(latestPositiveObsSeqByExt[exactKey] ?: 0L, seq),
            maxSize = 256,
        )
        if (normOwner == null) {
            val ownerlessKey = null to cleanId
            putBoundedLocked(
                latestPositiveObsSeqByExt,
                ownerlessKey,
                maxOf(latestPositiveObsSeqByExt[ownerlessKey] ?: 0L, seq),
                maxSize = 256,
            )
        }
        defaultManagerDiscovery?.recordPositiveExtensionObservationLocked(hubGen, normOwner, cleanId, seq)
    }

    private fun hasNewerPositiveObservationLocked(owner: String?, extensionId: String, sinceSeq: Long): Boolean {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return false
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val exact = latestPositiveObsSeqByExt[normOwner to cleanId] ?: 0L
        if (exact > sinceSeq) return true
        val ownerless = latestPositiveObsSeqByExt[null to cleanId] ?: 0L
        if (ownerless > sinceSeq) return true
        if (normOwner == null) {
            if (latestPositiveObsSeqByExt.any { (k, seq) -> k.second == cleanId && seq > sinceSeq }) return true
        }
        return defaultManagerDiscovery?.hasNewerPositiveExtensionObservationLocked(
            currentHubGen = currentGenLocked(),
            owner = normOwner,
            extensionId = cleanId,
            sinceObsSeq = sinceSeq,
            allowOwnerlessForOwner = true,
        ) == true
    }

    private fun isMatchingDetailLoadedLocked(owner: String?, extensionId: String): Boolean {
        val ext = state.value.extensions
        val detail = ext.selectedDetail ?: return false
        val idMatches = ext.selectedExtensionId == extensionId || detail.extension.id == extensionId
        if (!idMatches) return false
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val selOwner = SpatialAssistantGovernanceModel.normalizeManager(detail.extension.manager ?: ext.selectedExtensionManager)
        return normOwner == null || selOwner == null || selOwner == normOwner
    }

    /**
     * R51-P1-3 / R52-P2-3: Records positive extension presence from authoritative/legacy listings under
     * [hubStorageLock] stamped with [fetchStartObsSeq] (captured BEFORE the listing HTTP GET!), so older
     * in-flight listings started before an uninstall can NEVER suppress a genuine pack-probe 404 while fresh
     * post-reinstall listings DO fence delayed pre-install 404s!
     */
    internal fun onInstalledExtensionsObservedLocked(
        expectedHubGen: Long,
        installedExtensions: List<HubExtension>,
        fetchStartObsSeq: Long = 0L,
    ) {
        if (currentGenLocked() != expectedHubGen || isDemoLocked()) return
        val obsSeq = if (fetchStartObsSeq > 0L) fetchStartObsSeq else nextPositiveObsSeqLocked(expectedHubGen)
        installedExtensions.forEach { row ->
            recordPositiveExtensionObservationLocked(expectedHubGen, row.manager, row.id, explicitSeq = obsSeq)
        }
        // R59-P1-1 / R62-P1-1: If an uninstall prompt is open and this authoritative listing either reveals a
        // canonical identity revert (exact `prompt.extensionId` reappearing after probing `old -> new`) OR reveals
        // a newly installed/changed pack member while `includeMembers=true`, invalidate undispatched consent immediately!
        val m = state.value.extensionMarkets
        val curPrompt = m.uninstallPrompt ?: return
        val currentDefault = resolveConcreteDefaultOwnerLocked(expectedHubGen, isDemo = false)
        val promptOwner = SpatialAssistantGovernanceModel.normalizeManager(curPrompt.targetOwner)
            ?: if (curPrompt.fromMarketCatalog) currentDefault else null
        val canonicalChanged = promptCanonicalIdentityChangedLocked(
            prompt = curPrompt,
            owner = promptOwner,
            currentDefaultOwner = currentDefault,
            installedSnapshot = installedExtensions,
        )
        val packMembersChanged = curPrompt.isPack && curPrompt.includeMembers && packUninstallMembersChangedLocked(
            prompt = curPrompt,
            owner = promptOwner,
            currentDefaultOwner = currentDefault,
            installedSnapshot = installedExtensions,
        )
        if (canonicalChanged || packMembersChanged) {
            val alreadyDispatchedOnWire = m.uninstalling && uninstallDispatchedSeq == uninstallSeq && uninstallSeq > 0L
            if (alreadyDispatchedOnWire) {
                if (canonicalChanged) {
                    val startObs = activeLocalUninstallStartBySeq[uninstallSeq]?.second ?: 0L
                    if (fetchStartObsSeq == 0L || fetchStartObsSeq >= startObs) {
                        supersededUninstallSeqs.add(uninstallSeq)
                        // R76-P2-1 / R76-P2-2: Record the canonical-revert watermark ONLY on first detection
                        // per active uninstall sequence so repeated identical listings never advance it past
                        // a fresh post-revert uninstall, and also persist it per `(owner, extId)` so delayed
                        // pre-revert `Running -> Succeeded` events spanning HTTP completion remain suppressed!
                        if (!canonicalRevertedObsSeqByUninstallSeq.containsKey(uninstallSeq)) {
                            canonicalRevertedObsSeqByUninstallSeq[uninstallSeq] = obsSeq
                            val normPromptOwner = SpatialAssistantGovernanceModel.normalizeManager(promptOwner)
                            val revKey = normPromptOwner to curPrompt.extensionId
                            val prevExtRev = latestCanonicalRevertObsSeqByExt[revKey] ?: 0L
                            putBoundedLocked(
                                latestCanonicalRevertObsSeqByExt,
                                revKey,
                                maxOf(prevExtRev, obsSeq),
                                maxSize = 64,
                            )
                        }
                    }
                } else {
                    // R60-P2-9: Record member drift separately from target supersession so an already-dispatched pack
                    // DELETE seeing a removed member during deletion NEVER suppresses genuine target eviction/warnings!
                    packMemberDriftedUninstallSeqs.add(uninstallSeq)
                }
            } else {
                uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null; uninstallPackProbeSeq++
                if (m.uninstalling) {
                    uninstallJob?.cancel(); uninstallJob = null; uninstallRequireLegacy = false; uninstallSeq++
                }
                state.update { cur ->
                    if (cur.extensionMarkets.uninstallPrompt?.promptToken != curPrompt.promptToken) {
                        cur
                    } else {
                        cur.copy(
                            extensionMarkets = cur.extensionMarkets.copy(
                                uninstalling = false,
                                uninstallPrompt = null,
                            ),
                        )
                    }
                }
            }
        }
    }

    private fun nextPreviewConsentTokenLocked(
        prevState: SpatialExtensionMarketsState,
        nextPreview: ExtensionPreview?,
    ): Long {
        if (nextPreview == null) return 0L
        if (prevState.activePreview === nextPreview && prevState.previewConsentToken > 0L) {
            return prevState.previewConsentToken
        }
        return ++previewConsentSeq
    }

    private fun sanitizeNeedsConsentPreview(op: ExtensionOperation): Pair<ExtensionPreview?, String?> {
        val opPreviewId = op.previewId?.trim()?.takeIf(String::isNotEmpty)
        val nestedPreview = op.preview
        val nestedPreviewId = nestedPreview?.previewId?.trim()?.takeIf(String::isNotEmpty)
        // R61-P2-1: Operation-level `previewId` is authoritative whenever present; reject any payload where
        // operation-level and nested preview IDs disagree (or nested preview omits its ID when op specifies one)!
        if (opPreviewId != null && nestedPreview != null && nestedPreviewId != opPreviewId) {
            return null to opPreviewId
        }
        return nestedPreview to (opPreviewId ?: nestedPreviewId)
    }

    private fun recordObservedConsentPreviewIdLocked(opId: String, previewId: String?) {
        val cleanOpId = opId.trim()
        val cleanPrevId = previewId?.trim()?.takeIf(String::isNotEmpty)
        if (cleanOpId.isEmpty()) return
        if (cleanPrevId != null) {
            latestObservedConsentPreviewId = cleanOpId to cleanPrevId
        } else if (latestObservedConsentPreviewId?.first != cleanOpId) {
            latestObservedConsentPreviewId = null
        }
    }

    private fun clearObservedConsentPreviewIdLocked(opId: String? = null) {
        if (opId == null || latestObservedConsentPreviewId?.first == opId.trim()) {
            latestObservedConsentPreviewId = null
        }
    }

    private fun <K, V> putBoundedLocked(map: LinkedHashMap<K, V>, key: K, value: V, maxSize: Int = 128) {
        map.remove(key)
        map[key] = value
        while (map.size > maxSize) {
            val oldest = map.keys.firstOrNull() ?: break
            map.remove(oldest)
        }
    }

    private fun pruneExpiredCompletedLocalUninstallsLocked(nowMs: Long = nowProvider().toEpochMilli()) {
        val it = recentCompletedLocalUninstalls.entries.iterator()
        while (it.hasNext()) {
            val entry = it.next()
            if ((nowMs - entry.value.recordedAtMs) >= COMPLETED_LOCAL_UNINSTALL_TTL_MS) {
                it.remove()
            }
        }
    }

    private fun pruneOwnerNonUninstallMarksLocked() {
        pruneExpiredCompletedLocalUninstallsLocked()
        var minActive = Long.MAX_VALUE
        var hasAnyActive = false
        for (pair in activeLocalUninstallStartBySeq.values) {
            hasAnyActive = true
            if (pair.first < minActive) minActive = pair.first
        }
        for (start in observedOperationStartByKey.values) {
            hasAnyActive = true
            if (start.nonUninstallEpoch < minActive) minActive = start.nonUninstallEpoch
        }
        for (completed in recentCompletedLocalUninstalls.values) {
            hasAnyActive = true
            if (completed.startNonUninstallEpoch < minActive) minActive = completed.startNonUninstallEpoch
        }
        if (!hasAnyActive) {
            ownerNonUninstallMarks.clear()
            return
        }
        ownerNonUninstallMarks.removeAll { it.nonUninstallEpoch <= minActive }
        while (ownerNonUninstallMarks.size > MAX_OWNER_NON_UNINSTALL_MARKS) {
            ownerNonUninstallMarks.removeAt(ownerNonUninstallMarks.lastIndex)
        }
    }

    private fun recordNotifiedRemovedIdLocked(seq: Long, id: String) {
        if (seq <= 0L) return
        val clean = id.trim()
        if (clean.isEmpty()) return
        val existing = notifiedRemovedIdsBySeq.remove(seq) ?: LinkedHashSet()
        existing.add(clean)
        notifiedRemovedIdsBySeq[seq] = existing
        while (notifiedRemovedIdsBySeq.size > 16) {
            val oldest = notifiedRemovedIdsBySeq.keys.firstOrNull() ?: break
            notifiedRemovedIdsBySeq.remove(oldest)
        }
    }

    private fun wasRemovedIdAlreadyNotifiedForSeqLocked(seq: Long, id: String): Boolean {
        if (seq <= 0L) return false
        val clean = id.trim()
        if (clean.isEmpty()) return false
        return notifiedRemovedIdsBySeq[seq]?.contains(clean) == true
    }

    private fun resolveUninstallPrimaryIdsLocked(
        prompt: SpatialUninstallPrompt,
        dispatchTargetOwner: String?,
        currentDefaultOwner: String?,
    ): Set<String> {
        val extSt = state.value.extensions
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(dispatchTargetOwner)
        val selOwner = SpatialAssistantGovernanceModel.normalizeManager(
            extSt.selectedDetail?.extension?.manager ?: extSt.selectedExtensionManager,
        )
        val selectedMatchesOwner = normOwner == null || selOwner == null || selOwner == normOwner
        val canonicalSelectedId = extSt
            .takeIf { selectedMatchesOwner && it.selectedExtensionId == prompt.extensionId }
            ?.selectedDetail
            ?.extension
            ?.id
            ?.trim()
            ?.takeIf(String::isNotEmpty)
        val aliasCanonicalId = extSt.renamedAliases[normOwner to prompt.extensionId]
            ?: extSt.renamedAliases[null to prompt.extensionId].takeIf { normOwner == null }
            ?: if (normOwner == null) {
                extSt.renamedAliases.entries.firstOrNull { it.key.second == prompt.extensionId }?.value
            } else {
                null
            }
        val exactPromptInstalled = state.value.hubParity.extensions.any { row ->
            row.id == prompt.extensionId && extensionMatchesOwner(row.manager, dispatchTargetOwner, currentDefaultOwner)
        }
        val initialCanonical = prompt.initialCanonicalId
            .trim()
            .takeIf { it.isNotEmpty() && !exactPromptInstalled }
        val probedCanonical = prompt.probedCanonicalId
            ?.trim()
            ?.takeIf { it.isNotEmpty() && !exactPromptInstalled }
        return linkedSetOf<String>().apply {
            prompt.extensionId.trim().takeIf(String::isNotEmpty)?.let(::add)
            canonicalSelectedId?.let(::add)
            aliasCanonicalId?.let(::add)
            initialCanonical?.let(::add)
            probedCanonical?.let(::add)
        }
    }

    private fun cleanupUninstallSeqTrackingLocked(seq: Long) {
        activeLocalUninstallStartBySeq.remove(seq)
        activeUninstallPrimaryIdsBySeq.remove(seq)
        supersededUninstallSeqs.remove(seq)
        supersededInstallEpochByUninstallSeq.remove(seq)
        canonicalRevertedObsSeqByUninstallSeq.remove(seq)
        packMemberDriftedUninstallSeqs.remove(seq)
        wsObservedUninstallSeqs.remove(seq)
        wsObservedUninstallRemovedIdsBySeq.remove(seq)
        wsObservedUninstallWarningsBySeq.remove(seq)
        pruneOwnerNonUninstallMarksLocked()
    }

    private fun recordCompletedLocalUninstallLocked(
        owner: String?,
        removedIds: Collection<String>,
        startNonUninstallEpoch: Long,
        completedObsSeq: Long,
    ) {
        val nowMs = nowProvider().toEpochMilli()
        pruneExpiredCompletedLocalUninstallsLocked(nowMs)
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val record = CompletedLocalUninstall(
            startNonUninstallEpoch = startNonUninstallEpoch,
            completedObsSeq = completedObsSeq,
            recordedAtMs = nowMs,
        )
        for (rawId in removedIds) {
            val clean = rawId.trim()
            if (clean.isEmpty()) continue
            putBoundedLocked(recentCompletedLocalUninstalls, normOwner to clean, record)
        }
    }

    private fun recordNonUninstallTimestampLocked(
        hubGen: Long,
        owner: String?,
        completedIds: Collection<String>,
        op: ExtensionOperation,
    ) {
        val ts = SpatialAssistantGovernanceModel.parseOperationOrderInstant(
            operation = op,
            preferCompletionTime = true,
        ) ?: return
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        for (rawId in completedIds) {
            val clean = rawId.trim()
            if (clean.isEmpty()) continue
            val key = normOwner to clean
            val prev = lastNonUninstallTimestampByExt[key]
            if (prev == null || ts.isAfter(prev)) {
                putBoundedLocked(lastNonUninstallTimestampByExt, key, ts)
                putBoundedLocked(lastNonUninstallTimestampEpochByExt, key, nonUninstallCompletionEpochSeq)
            } else if (!ts.isBefore(prev)) {
                val prevEpoch = lastNonUninstallTimestampEpochByExt[key] ?: 0L
                if (nonUninstallCompletionEpochSeq > prevEpoch) {
                    putBoundedLocked(lastNonUninstallTimestampEpochByExt, key, nonUninstallCompletionEpochSeq)
                }
            }
            defaultManagerDiscovery?.recordNonUninstallTimestampLocked(hubGen, normOwner, clean, ts)
        }
    }

    private fun establishedAliasesForExtensionLocked(
        extensionId: String,
        owner: String?,
        currentDefaultOwner: String?,
        allowDefaultFallback: Boolean = false,
        extSt: SpatialExtensionsState = state.value.extensions,
    ): Set<String> {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return emptySet()
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        return extSt.renamedAliases.entries.mapNotNull { (key, canonical) ->
            val (aliasOwnerRaw, aliasIdRaw) = key
            val aliasId = aliasIdRaw.trim()
            val canonicalId = canonical.trim()
            if (aliasId != cleanId || canonicalId.isEmpty()) return@mapNotNull null
            val aliasOwner = SpatialAssistantGovernanceModel.normalizeManager(aliasOwnerRaw)
            val ownerMatches = when {
                aliasOwner != null && normOwner != null -> aliasOwner == normOwner
                aliasOwner == null && normOwner == null -> true
                aliasOwner == null && normOwner != null -> currentDefaultOwner == null || currentDefaultOwner == normOwner
                allowDefaultFallback && aliasOwner != null && normOwner == null ->
                    currentDefaultOwner != null && aliasOwner == currentDefaultOwner
                else -> false
            }
            canonicalId.takeIf { ownerMatches }
        }.toSet()
    }

    private fun promptCanonicalIdentityChangedLocked(
        prompt: SpatialUninstallPrompt,
        owner: String?,
        currentDefaultOwner: String?,
        installedSnapshot: List<HubExtension>? = null,
    ): Boolean {
        val effOwner = SpatialAssistantGovernanceModel.normalizeManager(owner ?: prompt.targetOwner)
        val extSt = state.value.extensions
        val probedCanon = prompt.probedCanonicalId?.trim()?.takeIf(String::isNotEmpty)
        val baselineCanonical = probedCanon ?: prompt.initialCanonicalId.trim().ifBlank { prompt.extensionId }
        val aliasTargets = establishedAliasesForExtensionLocked(
            extensionId = prompt.extensionId,
            owner = effOwner,
            currentDefaultOwner = currentDefaultOwner,
            allowDefaultFallback = prompt.fromMarketCatalog,
            extSt = extSt,
        )
        if (aliasTargets.any { it != baselineCanonical }) {
            return true
        }
        // R62-P1-1: If the prompt resolved an alias (`baselineCanonical != prompt.extensionId`) and an authoritative
        // listing later introduces an exact installation matching `prompt.extensionId` on the same owner (with NO
        // selected detail or alias map update), exact ID now shadows the alias under Go `identity.go` -> reject!
        if (baselineCanonical != prompt.extensionId) {
            val checkOwner = effOwner ?: if (prompt.fromMarketCatalog) currentDefaultOwner else null
            if (prompt.probedCanonicalObsSeq > 0L && hasPostInstallPositiveObservationLocked(
                    owner = checkOwner,
                    extensionId = prompt.extensionId,
                    sinceObsSeq = prompt.probedCanonicalObsSeq,
                    currentDefaultOwner = currentDefaultOwner,
                    allowAnyManagerWhenOwnerless = false,
                )
            ) {
                return true
            }
            val rows = installedSnapshot ?: state.value.hubParity.extensions
            val exactPromptInstalled = rows.any { row ->
                row.id.trim() == prompt.extensionId &&
                    extensionMatchesOwner(
                        extManager = row.manager,
                        targetOwner = checkOwner,
                        currentDefaultOwner = currentDefaultOwner,
                    )
            }
            if (exactPromptInstalled && prompt.extensionId !in prompt.baselineOwnerInstalledIds) {
                return true
            }
        }
        val detail = extSt.selectedDetail ?: return false
        val selId = extSt.selectedExtensionId?.trim().orEmpty()
        val detailId = detail.extension.id.trim()
        if (detailId.isEmpty()) return false
        val matchesPrompt = selId == prompt.extensionId ||
            detailId == prompt.extensionId ||
            (probedCanon != null && (selId == probedCanon || detailId == probedCanon)) ||
            selId in aliasTargets ||
            detailId in aliasTargets
        if (!matchesPrompt) return false
        val detailOwner = SpatialAssistantGovernanceModel.normalizeManager(
            detail.extension.manager ?: extSt.selectedExtensionManager,
        )
        val ownerMatches = when {
            detailOwner != null && effOwner != null -> detailOwner == effOwner
            detailOwner == null && effOwner == null -> true
            detailOwner == null && effOwner != null -> currentDefaultOwner == null || currentDefaultOwner == effOwner
            prompt.fromMarketCatalog && detailOwner != null && effOwner == null ->
                currentDefaultOwner != null && detailOwner == currentDefaultOwner
            else -> false
        }
        // R62: Compare strictly against `baselineCanonical` (NOT `prompt.extensionId`), so reverting from a probed
        // canonical alias `new` back to an exact installation `old` is detected as a target identity change!
        return ownerMatches && detailId != baselineCanonical
    }

    private fun liveDeclaredPackMemberIdsLocked(
        extensionId: String,
        owner: String?,
        currentDefaultOwner: String?,
        allowDefaultFallback: Boolean = false,
        knownCanonicalId: String? = null,
    ): Set<String>? {
        val extSt = state.value.extensions
        val detail = extSt.selectedDetail ?: return null
        val selId = extSt.selectedExtensionId?.trim().orEmpty()
        val detailId = detail.extension.id.trim()
        val cleanKnownCanonical = knownCanonicalId?.trim()?.takeIf(String::isNotEmpty)
        val aliasTargets = establishedAliasesForExtensionLocked(
            extensionId = extensionId,
            owner = owner,
            currentDefaultOwner = currentDefaultOwner,
            allowDefaultFallback = allowDefaultFallback,
            extSt = extSt,
        )
        val idMatches = selId == extensionId ||
            detailId == extensionId ||
            (cleanKnownCanonical != null && (selId == cleanKnownCanonical || detailId == cleanKnownCanonical)) ||
            selId in aliasTargets ||
            detailId in aliasTargets
        if (!idMatches) {
            return null
        }
        val detailOwner = SpatialAssistantGovernanceModel.normalizeManager(
            detail.extension.manager ?: extSt.selectedExtensionManager,
        )
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val ownerMatches = when {
            detailOwner != null && normOwner != null -> detailOwner == normOwner
            detailOwner == null && normOwner == null -> true
            detailOwner == null && normOwner != null -> currentDefaultOwner == null || currentDefaultOwner == normOwner
            allowDefaultFallback && detailOwner != null && normOwner == null ->
                currentDefaultOwner != null && detailOwner == currentDefaultOwner
            else -> false
        }
        if (!ownerMatches) return null
        return detail.extensionPack.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet()
    }

    private fun ownerInstalledExtensionIdsLocked(
        owner: String?,
        currentDefaultOwner: String?,
        installedSnapshot: List<HubExtension> = state.value.hubParity.extensions,
    ): Set<String> = installedSnapshot.mapNotNull { row ->
        val rid = row.id.trim()
        rid.takeIf { it.isNotEmpty() && extensionMatchesOwner(row.manager, owner, currentDefaultOwner) }
    }.toSet()

    private fun packUninstallMembersChangedLocked(
        prompt: SpatialUninstallPrompt,
        owner: String?,
        currentDefaultOwner: String?,
        installedSnapshot: List<HubExtension>? = null,
        newlyCompletedIds: Set<String> = emptySet(),
        sinceEpoch: Long? = null,
    ): Boolean {
        if (!prompt.isPack || !prompt.includeMembers) return false
        val effOwner = SpatialAssistantGovernanceModel.normalizeManager(owner ?: prompt.targetOwner)
        val liveList = installedSnapshot ?: state.value.hubParity.extensions
        val liveOwnerIds = ownerInstalledExtensionIdsLocked(effOwner, currentDefaultOwner, liveList)
        // R60-P1-1: Compare fresh owner-matched pack declaration membership against the consent baseline so a
        // refreshed pack detail expanding/changing members (including already-installed extensions!) ALWAYS
        // invalidates destructive uninstall consent!
        val liveDeclared = liveDeclaredPackMemberIdsLocked(
            extensionId = prompt.extensionId,
            owner = effOwner,
            currentDefaultOwner = currentDefaultOwner,
            allowDefaultFallback = prompt.fromMarketCatalog,
            knownCanonicalId = prompt.probedCanonicalId ?: prompt.initialCanonicalId.takeIf { it != prompt.extensionId },
        )
        if (liveDeclared != null) {
            if (prompt.declaredPackMemberIds.isNotEmpty() && liveDeclared != prompt.declaredPackMemberIds) {
                return true
            }
            if (prompt.declaredPackMemberIds.isEmpty() && liveDeclared.isNotEmpty()) {
                return true
            }
        }
        val effectiveDeclared = liveDeclared ?: prompt.declaredPackMemberIds
        return if (effectiveDeclared.isNotEmpty()) {
            val completedMember = newlyCompletedIds.any { it in effectiveDeclared } ||
                (sinceEpoch != null && effectiveDeclared.any { wasNonUninstallCompletedSinceLocked(effOwner, it, sinceEpoch) })
            if (completedMember) {
                true
            } else {
                val liveInstalledMembers = liveOwnerIds.intersect(effectiveDeclared)
                liveInstalledMembers != prompt.installedPackMemberIds &&
                    (liveOwnerIds.isNotEmpty() || prompt.installedPackMemberIds.isNotEmpty())
            }
        } else {
            val completedNew = newlyCompletedIds.any { it != prompt.extensionId && it !in prompt.baselineOwnerInstalledIds }
            if (completedNew) {
                true
            } else {
                (liveOwnerIds - prompt.extensionId - prompt.baselineOwnerInstalledIds).isNotEmpty()
            }
        }
    }

    /**
     * R60-P1-1 / R61-P1-1: Synchronously dismisses an open undispatched uninstall prompt (or records member drift if
     * already dispatched on wire) when a fresh owner-matched detail changes canonical identity OR publishes changed
     * pack member declarations across exact ID, requested ID, or established alias relationships!
     */
    private fun onExtensionDetailPackDeclarationObservedLocked(
        observedGen: Long,
        owner: String?,
        requestedExtensionId: String,
        canonicalExtensionId: String,
        declaredPackMemberIds: Set<String>,
    ) {
        if (currentGenLocked() != observedGen || isDemoLocked()) return
        val m = state.value.extensionMarkets
        val curPrompt = m.uninstallPrompt ?: return
        val currentDefault = resolveConcreteDefaultOwnerLocked(observedGen, isDemo = false)
        val promptOwner = SpatialAssistantGovernanceModel.normalizeManager(curPrompt.targetOwner)
            ?: if (curPrompt.fromMarketCatalog) currentDefault else null
        val normDetailOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val ownerMatches = promptOwner == null || normDetailOwner == null || promptOwner == normDetailOwner
        if (!ownerMatches) return
        val promptAliases = establishedAliasesForExtensionLocked(
            extensionId = curPrompt.extensionId,
            owner = promptOwner,
            currentDefaultOwner = currentDefault,
            allowDefaultFallback = curPrompt.fromMarketCatalog,
        )
        val probedCanon = curPrompt.probedCanonicalId?.trim()?.takeIf(String::isNotEmpty)
        val initialCanon = curPrompt.initialCanonicalId.trim().takeIf { it.isNotEmpty() && it != curPrompt.extensionId }
        val matchesPrompt = curPrompt.extensionId == requestedExtensionId ||
            curPrompt.extensionId == canonicalExtensionId ||
            (probedCanon != null && (requestedExtensionId == probedCanon || canonicalExtensionId == probedCanon)) ||
            (initialCanon != null && (requestedExtensionId == initialCanon || canonicalExtensionId == initialCanon)) ||
            requestedExtensionId in promptAliases ||
            canonicalExtensionId in promptAliases
        if (!matchesPrompt) return
        val baselineCanonical = probedCanon ?: curPrompt.initialCanonicalId.trim().ifBlank { curPrompt.extensionId }
        // R62: Compare strictly against `baselineCanonical` so reverting from a probed canonical alias `new` back to
        // an exact `old` installation (which takes priority on the hub!) immediately invalidates uninstall consent!
        val canonicalRenamed = canonicalExtensionId != baselineCanonical
        val declarationDrifted = curPrompt.isPack && curPrompt.includeMembers && (
            (curPrompt.declaredPackMemberIds.isNotEmpty() && declaredPackMemberIds != curPrompt.declaredPackMemberIds) ||
                (curPrompt.declaredPackMemberIds.isEmpty() && declaredPackMemberIds.isNotEmpty())
            )
        if (!canonicalRenamed && !declarationDrifted) return
        val alreadyDispatchedOnWire = m.uninstalling && uninstallDispatchedSeq == uninstallSeq && uninstallSeq > 0L
        if (alreadyDispatchedOnWire) {
            packMemberDriftedUninstallSeqs.add(uninstallSeq)
        } else {
            uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null; uninstallPackProbeSeq++
            if (m.uninstalling) {
                uninstallJob?.cancel(); uninstallJob = null; uninstallRequireLegacy = false; uninstallSeq++
            }
            state.update { cur ->
                if (cur.extensionMarkets.uninstallPrompt?.promptToken != curPrompt.promptToken) {
                    cur
                } else {
                    cur.copy(
                        extensionMarkets = cur.extensionMarkets.copy(
                            uninstalling = false,
                            uninstallPrompt = null,
                        ),
                    )
                }
            }
        }
    }

    // Stateful in-memory Demo overlays.
    private val demoMarkets = mutableListOf<ExtensionMarket>()
    private var demoMarketSeq: Int = 1

    private class LegacyMarketDispatchAbortedException : Exception()

    private data class LegacyHttpSpec(
        val pathSegments: List<String>,
        val method: String,
        val body: JsonObject? = null,
        val queryParams: List<Pair<String, String>> = emptyList(),
    )

    init {
        defaultManagerDiscovery?.addConcreteManagerObserver { observedGen, _ ->
            onConcreteManagerObservedLocked(observedGen)
        }
        defaultManagerDiscovery?.addExtensionDetailPackDeclarationObserver { observedGen, owner, reqId, canonId, declaredMembers ->
            onExtensionDetailPackDeclarationObservedLocked(observedGen, owner, reqId, canonId, declaredMembers)
        }
    }

    /**
     * R44-P1-1 / R44-P1-2 / R44-P1-3 / R45-P2-3: Synchronously cancels any in-flight legacy Market read/write,
     * preview/consent recovery, or uninstall write and invalidates cached legacy catalog/preview/prompt ownership
     * under [hubStorageLock] the instant ANY coordinator observes a concrete manager, scheduling a replacement
     * catalog refresh when Market was viewing or loading a legacy catalog!
     */
    private fun onConcreteManagerObservedLocked(observedGen: Long) {
        if (currentGenLocked() != observedGen || isDemoLocked()) return
        val m = state.value.extensionMarkets
        val cancelLegacyCatalog = catalogRequireLegacy && (catalogJob?.isActive == true || m.catalogLoading)
        val cancelMarketAction = marketActionRequireLegacy && (marketActionJob?.isActive == true || m.marketActionBusy)
        // R46-P2-2: Include `m.cancelingOperation` so a concrete manager arriving while legacy DELETE is in flight
        // cancels cleanly AND resets `cancelingOperation = false` instead of latching Market busy forever!
        val cancelPreviewOp = previewOpRequireLegacy &&
            (previewOpJob?.isActive == true || m.previewing || m.committingPreview || m.cancelingOperation)
        val cancelUninstall = uninstallRequireLegacy && (uninstallJob?.isActive == true || m.uninstalling)
        val clearLegacyCatalog = m.catalogLegacyAllowed
        val clearLegacyPreview = m.activePreview != null && m.previewTargetOwner == null && m.activeOperationOwner == null && m.previewLegacyAllowed
        // R47-P2-2: Also clear any settled/stranded ownerless legacy `activeOperation` (e.g. settled NeedsConsent
        // whose poll already cleared `previewOpRequireLegacy`!) so it can never remain blocking manager B!
        val clearLegacyActiveOp = m.activeOperation != null &&
            m.activeOperationOwner == null &&
            m.activeOperation.manager.isNullOrBlank() &&
            m.previewTargetOwner == null &&
            !m.committingPreview &&
            !m.cancelingOperation
        val clearLegacyPrompt = m.uninstallPrompt != null && m.uninstallPrompt.targetOwner == null && m.uninstallPrompt.legacyOwnerAllowed && !m.uninstalling
        val firstConcreteObservation = concreteObservedHubGen != observedGen
        if (firstConcreteObservation) {
            concreteObservedHubGen = observedGen
        }
        if (!cancelLegacyCatalog && !cancelMarketAction && !cancelPreviewOp && !cancelUninstall && !clearLegacyCatalog && !clearLegacyPreview && !clearLegacyActiveOp && !clearLegacyPrompt) {
            if (firstConcreteObservation) {
                state.update { current ->
                    current.copy(
                        extensionMarkets = current.extensionMarkets.copy(
                            marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                        ),
                    )
                }
            }
            return
        }
        if (cancelLegacyCatalog) {
            catalogJob?.cancel()
            catalogJob = null
            catalogRequireLegacy = false
            catalogSeq++
        }
        // R46-P2-3: Always schedule replacement catalog loading directly when a legacy catalog was cached/loading
        // (even if a legacy consent recovery / preview / cancel / market action was ALSO canceled!), and only defer
        // catalog replacement to the canceled job's `finally` when no immediate replacement was scheduled here!
        val shouldScheduleCatalogReplacement = (cancelLegacyCatalog || clearLegacyCatalog) &&
            (catalogJob == null || catalogJob?.isActive != true) &&
            (m.activeTab == SpatialExtensionsTab.Market || m.catalog != null || cancelLegacyCatalog)
        if (cancelMarketAction) {
            if (!shouldScheduleCatalogReplacement) {
                marketActionCanceledByConcreteSeq = marketActionSeq
            }
            marketActionJob?.cancel()
            marketActionJob = null
            marketActionRequireLegacy = false
            marketActionSeq++
        }
        if (cancelPreviewOp) {
            if (!shouldScheduleCatalogReplacement) {
                previewOpCanceledByConcreteSeq = previewOpSeq
            }
            previewOpJob?.cancel()
            previewOpJob = null
            previewOpRequireLegacy = false
            activeOperationIsLegacy = false
            retryingSourceOpId = null
            retryingSourceOpSeq = 0L
            retryingSourceSupersededOp = null
            previewOpSeq++
        } else if (clearLegacyPreview || clearLegacyActiveOp) {
            activeOperationIsLegacy = false
        }
        if (cancelUninstall) {
            if (!shouldScheduleCatalogReplacement) {
                uninstallCanceledByConcreteSeq = uninstallSeq
            }
            uninstallJob?.cancel()
            uninstallJob = null
            uninstallRequireLegacy = false
            uninstallSeq++
        }
        state.update { current ->
            val curM = current.extensionMarkets
            val dropPreview = cancelPreviewOp || clearLegacyPreview
            val dropLegacyActiveOp = (cancelPreviewOp || clearLegacyPreview || clearLegacyActiveOp) &&
                curM.activeOperation != null &&
                curM.activeOperationOwner == null &&
                curM.activeOperation.manager.isNullOrBlank()
            val dropPrompt = cancelUninstall || clearLegacyPrompt
            val showOwnerChanged = cancelMarketAction || cancelPreviewOp || cancelUninstall
            current.copy(
                extensionMarkets = curM.copy(
                    catalog = if (clearLegacyCatalog || cancelLegacyCatalog || showOwnerChanged) null else curM.catalog,
                    catalogOwner = if (clearLegacyCatalog || cancelLegacyCatalog || showOwnerChanged) null else curM.catalogOwner,
                    catalogLegacyAllowed = false,
                    catalogLoading = if (shouldScheduleCatalogReplacement) true else if (cancelLegacyCatalog) false else curM.catalogLoading,
                    marketActionBusy = if (cancelMarketAction) false else curM.marketActionBusy,
                    marketOwnerEpoch = curM.marketOwnerEpoch + 1L,
                    previewing = if (dropPreview) false else curM.previewing,
                    committingPreview = if (dropPreview) false else curM.committingPreview,
                    cancelingOperation = if (cancelPreviewOp) false else curM.cancelingOperation,
                    activePreview = if (dropPreview) null else curM.activePreview,
                    previewConsentToken = if (dropPreview) 0L else curM.previewConsentToken,
                    previewLegacyAllowed = if (dropPreview) false else curM.previewLegacyAllowed,
                    activeOperation = if (dropLegacyActiveOp) null else curM.activeOperation,
                    activeOperationOwner = if (dropLegacyActiveOp) null else curM.activeOperationOwner,
                    previewTargetMarket = if (dropPreview && (curM.activeOperation == null || dropLegacyActiveOp)) null else curM.previewTargetMarket,
                    previewTargetId = if (dropPreview && (curM.activeOperation == null || dropLegacyActiveOp)) null else curM.previewTargetId,
                    previewUpgradeOf = if (dropPreview && (curM.activeOperation == null || dropLegacyActiveOp)) null else curM.previewUpgradeOf,
                    previewTargetOwner = if (dropPreview && (curM.activeOperation == null || dropLegacyActiveOp)) null else curM.previewTargetOwner,
                    uninstalling = if (cancelUninstall) false else curM.uninstalling,
                    uninstallPrompt = if (dropPrompt) null else curM.uninstallPrompt,
                    feedback = if (showOwnerChanged) {
                        SpatialMarketFeedback(
                            noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                            isError = true,
                        )
                    } else {
                        curM.feedback
                    },
                ),
            )
        }
        if (shouldScheduleCatalogReplacement) {
            val forceReload = cancelMarketAction || cancelPreviewOp || cancelUninstall
            (activeScopeLocked() ?: defaultScope).launchTracked {
                refreshCatalog(forceRefresh = forceReload, debounce = false, expectedHubGen = observedGen)
            }
        }
    }

    /**
     * R46-P2-1: Invalidates an open ownerless legacy detail pane when a detail-originated Market action (Upgrade or
     * Uninstall) runs after a concrete manager or multi-manager signal became visible, preventing silent redirection
     * to a newly arrived parity owner B!
     */
    private fun invalidateOwnerlessSelectedDetailIfConcreteLocked(hubGen: Long, targetExtensionId: String): Boolean {
        if (isDemoLocked()) return false
        val ext = state.value.extensions
        if (ext.selectedExtensionId != targetExtensionId) return false
        val selectedOwner = SpatialAssistantGovernanceModel.normalizeManager(ext.selectedExtensionManager)
            ?: SpatialAssistantGovernanceModel.normalizeManager(ext.selectedDetail?.extension?.manager)
        if (selectedOwner != null) return false
        val ownershipInvalidated = defaultManagerDiscovery?.isOwnershipInvalidatedLocked(hubGen) == true
        if (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) == null &&
            !hasMultiManagerSignalsLocked() &&
            !ownershipInvalidated
        ) {
            return false
        }
        val callbackHandled = onInvalidateOwnerlessSelectedDetailLocked?.invoke(hubGen) == true
        if (!callbackHandled) {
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
                        feedback = SpatialExtensionFeedback(noticeKind = null, isError = true),
                    ),
                )
            }
        }
        return true
    }

    /**
     * R49-P2-1: Bumps `marketOwnerEpoch` whenever parity-only invalidation closes an ownerless legacy detail so
     * any already-captured ownerless Upgrade or Uninstall callback is immediately fenced by epoch check!
     * Caller MUST hold [hubStorageLock].
     */
    internal fun onOwnerlessDetailInvalidatedLocked(expectedHubGen: Long) {
        if (currentGenLocked() != expectedHubGen || isDemoLocked()) return
        state.update { current ->
            current.copy(
                extensionMarkets = current.extensionMarkets.copy(
                    marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                ),
            )
        }
    }

    /**
     * R49-P2-7: Clears any matching open uninstall confirmation prompt when an owner-scoped detail GET returns
     * HTTP 404/410 confirming the extension no longer exists on that manager!
     */
    internal fun clearUninstallPromptIfMatching(
        expectedHubGen: Long,
        extensionId: String,
        targetOwner: String?,
    ) {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return
        val normTarget = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
        synchronized(hubStorageLock) {
            if (currentGenLocked() != expectedHubGen) return
            val m = state.value.extensionMarkets
            val prompt = m.uninstallPrompt ?: return
            if (m.uninstalling) return
            val pOwner = SpatialAssistantGovernanceModel.normalizeManager(prompt.targetOwner)
            val currentDefault = resolveConcreteDefaultOwnerLocked(expectedHubGen, isDemo = false)
            val effectivePromptOwner = pOwner ?: if (prompt.fromMarketCatalog) currentDefault else null
            val ownerMatches = ownersEquivalentAssistantAlias(effectivePromptOwner, normTarget)
            if (prompt.extensionId == cleanId && ownerMatches) {
                uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null; uninstallPackProbeSeq++
                state.update { cur ->
                    cur.copy(extensionMarkets = cur.extensionMarkets.copy(uninstallPrompt = null))
                }
            }
        }
    }

    /** Cancels all in-flight market/catalog/install/uninstall jobs and clears Demo overlays on hub teardown. */
    fun clearLocked() {
        catalogJob?.cancel(); catalogJob = null; catalogSeq++
        catalogRequireLegacy = false
        marketActionJob?.cancel(); marketActionJob = null; marketActionSeq++
        marketActionRequireLegacy = false; marketActionCanceledByConcreteSeq = 0L
        previewOpJob?.cancel(); previewOpJob = null; previewOpSeq++
        previewOpRequireLegacy = false; activeOperationIsLegacy = false; previewOpCanceledByConcreteSeq = 0L
        agreeOrRetryPostInFlightSeq = 0L
        retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
        uninstallJob?.cancel(); uninstallJob = null; uninstallSeq++
        uninstallDispatchedSeq = 0L
        supersededUninstallSeqs.clear()
        supersededInstallEpochByUninstallSeq.clear()
        canonicalRevertedObsSeqByUninstallSeq.clear()
        latestCanonicalRevertObsSeqByExt.clear()
        packMemberDriftedUninstallSeqs.clear()
        handledRemoteUninstallOpIds.clear()
        inFlightAmbiguousVerifyOpIds.clear()
        wsObservedUninstallSeqs.clear()
        wsObservedUninstallRemovedIdsBySeq.clear()
        wsObservedUninstallWarningsBySeq.clear()
        notifiedRemovedIdsBySeq.clear()
        activeUninstallPrimaryIdsBySeq.clear()
        definitiveRejectedUninstallSeqs.clear()
        unverifiedEndedUninstallSeqs.clear()
        uninstallFailureFeedbackOwner = null
        observedOperationStartByKey.clear()
        activeLocalUninstallStartBySeq.clear()
        recentCompletedLocalUninstalls.clear()
        lastNonUninstallTimestampByExt.clear()
        lastNonUninstallTimestampEpochByExt.clear()
        latestObservedConsentPreviewId = null
        uninstallRequireLegacy = false; uninstallCanceledByConcreteSeq = 0L
        nonUninstallCompletionEpochSeq = 0L
        lastNonUninstallCompletedSeqByExt.clear()
        ownerNonUninstallMarks.clear()
        reconnectEpoch = 0L
        readySocketGen = null
        uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null; uninstallPackProbeSeq++
        positiveExtensionObsSeq = 0L
        latestPositiveObsSeqByExt.clear()
        concreteObservedHubGen = -1L
        demoMarkets.clear()
        demoMarketSeq = 1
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

    private fun activeApiLocked(hubGen: Long): ExtensionManagement? {
        apiProvider?.let { return it(hubGen) }
        return activeExtensionManagementLocked()
    }

    private fun isDemoLocked(): Boolean =
        activeDemoHubLocked() != null && activeLiveConnectionLocked() == null && apiProvider == null

    private fun isBusyWithInstallOrUninstallLocked(): Boolean {
        val m = state.value.extensionMarkets
        return m.previewing || m.committingPreview || m.cancelingOperation || m.uninstalling || m.activeOperation?.active == true
    }

    private data class SucceededCompletionAction(
        val isUninstall: Boolean,
        val extensionId: String,
        val mutatedExtensionIds: List<String>,
        val resolvedOwner: String?,
        val shouldRefreshCatalog: Boolean,
    )

    /**
     * R43-P2-4: Shared owner-scoped completion handler for both polled and pushed `Succeeded` extension operations,
     * atomically fencing stale catalogs and reconciling uninstalls or selected-detail upgrades.
     */
    /**
     * R55-P2-2: Returns whether the currently cached Market catalog belongs to [owner] (never crossing concrete
     * manager boundaries between manager A's catalog and manager B's detail/operation!). Caller MUST hold [hubStorageLock].
     */
    private fun catalogMatchesOwnerLocked(
        owner: String?,
        currentDefaultOwner: String?,
        allowDefaultFallback: Boolean = false,
    ): Boolean {
        val m = state.value.extensionMarkets
        if (m.catalog == null) return false
        val normCatOwner = SpatialAssistantGovernanceModel.normalizeManager(m.catalogOwner)
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        return when {
            normCatOwner != null && normOwner != null -> normCatOwner == normOwner
            normCatOwner == null && normOwner == null -> m.catalogLegacyAllowed
            allowDefaultFallback && normOwner == null && normCatOwner != null ->
                currentDefaultOwner != null && normCatOwner == currentDefaultOwner
            else -> false
        }
    }

    /**
     * R55-P1-2 / R58-F3: Records a completed non-uninstall install/upgrade operation per `(owner, extId)` and appends
     * an owner-scoped `(nonUninstallEpoch, positiveObsSeq)` mark so both queued undispatched uninstalls AND delayed
     * pack DELETE member evictions can safely distinguish reinstalled bundled members from confirmed absent members!
     * Caller MUST hold [hubStorageLock].
     */
    private fun recordNonUninstallCompletionLocked(
        hubGen: Long,
        owner: String?,
        completedIds: Collection<String>,
    ) {
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        var recordedAny = false
        for (rawId in completedIds) {
            val clean = rawId.trim()
            if (clean.isEmpty()) continue
            val seq = ++nonUninstallCompletionEpochSeq
            putBoundedLocked(lastNonUninstallCompletedSeqByExt, normOwner to clean, seq, maxSize = 256)
            if (normOwner == null) {
                putBoundedLocked(lastNonUninstallCompletedSeqByExt, null to clean, seq, maxSize = 256)
            }
            recordedAny = true
        }
        if (recordedAny) {
            val markObsSeq = nextPositiveObsSeqLocked(hubGen)
            // R61-P2-10: Keep `ownerNonUninstallMarks` strictly bounded to active uninstall / remote-op /
            // recent-completed-uninstall floors and deduplicate redundant same-owner marks past the latest floor!
            pruneOwnerNonUninstallMarksLocked()
            var maxActive = Long.MIN_VALUE
            var hasAnyActive = false
            for (pair in activeLocalUninstallStartBySeq.values) {
                hasAnyActive = true
                if (pair.first > maxActive) maxActive = pair.first
            }
            for (start in observedOperationStartByKey.values) {
                hasAnyActive = true
                if (start.nonUninstallEpoch > maxActive) maxActive = start.nonUninstallEpoch
            }
            for (completed in recentCompletedLocalUninstalls.values) {
                hasAnyActive = true
                if (completed.startNonUninstallEpoch > maxActive) maxActive = completed.startNonUninstallEpoch
            }
            if (hasAnyActive) {
                val redundantSameOwner = ownerNonUninstallMarks.any {
                    it.owner == normOwner && it.nonUninstallEpoch > maxActive
                }
                if (!redundantSameOwner) {
                    ownerNonUninstallMarks.add(
                        OwnerNonUninstallMark(
                            owner = normOwner,
                            nonUninstallEpoch = nonUninstallCompletionEpochSeq,
                            positiveObsSeq = markObsSeq,
                        ),
                    )
                    while (ownerNonUninstallMarks.size > MAX_OWNER_NON_UNINSTALL_MARKS) {
                        ownerNonUninstallMarks.removeAt(ownerNonUninstallMarks.lastIndex)
                    }
                }
            }
            for (rawId in completedIds) {
                val clean = rawId.trim()
                if (clean.isNotEmpty()) {
                    defaultManagerDiscovery?.recordNonUninstallExtensionMutationLocked(hubGen, normOwner, clean)
                }
            }
        }
    }

    private fun ownersEquivalentAssistantAlias(ownerA: String?, ownerB: String?): Boolean {
        val normA = SpatialAssistantGovernanceModel.normalizeManager(ownerA)
        val normB = SpatialAssistantGovernanceModel.normalizeManager(ownerB)
        if (normA == normB) return true
        return (normA == null && normB == persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER) ||
            (normB == null && normA == persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER)
    }

    private fun earliestNonUninstallObsSeqAfterLocked(
        owner: String?,
        sinceEpoch: Long,
        allowAnyManagerWhenOwnerless: Boolean = false,
    ): Long? {
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        return ownerNonUninstallMarks.firstOrNull { mark ->
            if (mark.nonUninstallEpoch <= sinceEpoch) return@firstOrNull false
            when {
                normOwner != null -> mark.owner == normOwner || (mark.owner == null && normOwner == persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER)
                allowAnyManagerWhenOwnerless -> true
                else -> mark.owner == null || mark.owner == persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER
            }
        }?.positiveObsSeq
    }

    private fun hasPostInstallPositiveObservationLocked(
        owner: String?,
        extensionId: String,
        sinceObsSeq: Long,
        currentDefaultOwner: String?,
        allowAnyManagerWhenOwnerless: Boolean = false,
    ): Boolean {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return false
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val exact = latestPositiveObsSeqByExt[normOwner to cleanId] ?: 0L
        if (exact > sinceObsSeq) return true
        val allowOwnerless = normOwner == null ||
            normOwner == persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER ||
            (!hasMultiManagerSignalsLocked() && currentDefaultOwner != null && normOwner == currentDefaultOwner)
        if (allowOwnerless) {
            val ownerless = latestPositiveObsSeqByExt[null to cleanId] ?: 0L
            if (ownerless > sinceObsSeq) return true
        }
        if (normOwner == null) {
            if (allowAnyManagerWhenOwnerless) {
                if (latestPositiveObsSeqByExt.any { (k, seq) -> k.second == cleanId && seq > sinceObsSeq }) return true
            } else {
                val asst = latestPositiveObsSeqByExt[persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER to cleanId] ?: 0L
                if (asst > sinceObsSeq) return true
            }
        }
        if (normOwner == null && !allowAnyManagerWhenOwnerless) {
            val dmd = defaultManagerDiscovery ?: return false
            val gen = currentGenLocked()
            return dmd.hasNewerPositiveExtensionObservationLocked(
                currentHubGen = gen,
                owner = persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER,
                extensionId = cleanId,
                sinceObsSeq = sinceObsSeq,
                allowOwnerlessForOwner = true,
            )
        }
        return defaultManagerDiscovery?.hasNewerPositiveExtensionObservationLocked(
            currentHubGen = currentGenLocked(),
            owner = normOwner,
            extensionId = cleanId,
            sinceObsSeq = sinceObsSeq,
            allowOwnerlessForOwner = allowOwnerless,
        ) == true
    }

    private fun lookupObservedOperationStartEntryLocked(
        owner: String?,
        opId: String,
    ): Pair<Pair<String?, String>, ObservedOperationStart>? {
        val exactKey = owner to opId
        observedOperationStartByKey[exactKey]?.let { return exactKey to it }
        val aliasKey = when (owner) {
            null -> persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER to opId
            persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER -> null to opId
            else -> null
        }
        return aliasKey?.let { k -> observedOperationStartByKey[k]?.let { k to it } }
    }

    private fun lookupObservedOperationStartLocked(
        owner: String?,
        opId: String,
        remove: Boolean,
    ): ObservedOperationStart? {
        val exactKey = owner to opId
        val exact = if (remove) observedOperationStartByKey.remove(exactKey) else observedOperationStartByKey[exactKey]
        val aliasKey = when (owner) {
            null -> persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER to opId
            persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER -> null to opId
            else -> null
        }
        val alias = aliasKey?.let { k ->
            if (remove) observedOperationStartByKey.remove(k) else observedOperationStartByKey[k]
        }
        return exact ?: alias
    }

    private fun isRemoteUninstallOpDedupedLocked(owner: String?, opId: String): Boolean {
        val exactKey = owner to opId
        if (handledRemoteUninstallOpIds.containsKey(exactKey) || exactKey in inFlightAmbiguousVerifyOpIds) {
            return true
        }
        val aliasKey = when (owner) {
            null -> persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER to opId
            persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER -> null to opId
            else -> return false
        }
        return handledRemoteUninstallOpIds.containsKey(aliasKey) || aliasKey in inFlightAmbiguousVerifyOpIds
    }

    private fun hasCanonicalRevertAfterLocked(
        owner: String?,
        extensionId: String?,
        sinceObsSeq: Long,
    ): Boolean {
        val clean = extensionId?.trim().orEmpty()
        if (clean.isEmpty()) return false
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        if ((latestCanonicalRevertObsSeqByExt[normOwner to clean] ?: 0L) > sinceObsSeq) return true
        if (normOwner == null || normOwner == persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER) {
            if ((latestCanonicalRevertObsSeqByExt[null to clean] ?: 0L) > sinceObsSeq) return true
            if ((latestCanonicalRevertObsSeqByExt[persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER to clean] ?: 0L) > sinceObsSeq) {
                return true
            }
        }
        return false
    }

    private fun isLocalTimestampSupersededLocked(
        owner: String?,
        extensionId: String,
        opTimestamp: java.time.Instant,
    ): Boolean {
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val exactTs = lastNonUninstallTimestampByExt[normOwner to extensionId]
        if (exactTs != null && opTimestamp.isBefore(exactTs)) return true
        val aliasOwner = when (normOwner) {
            null -> persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER
            persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER -> null
            else -> return false
        }
        val aliasTs = lastNonUninstallTimestampByExt[aliasOwner to extensionId]
        return aliasTs != null && opTimestamp.isBefore(aliasTs)
    }

    private fun latestNonUninstallEpochLocked(
        owner: String?,
        extensionId: String?,
    ): Long {
        val clean = extensionId?.trim().orEmpty()
        if (clean.isEmpty()) return 0L
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        var maxEpoch = lastNonUninstallCompletedSeqByExt[normOwner to clean] ?: 0L
        if (normOwner == null || normOwner == persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER) {
            maxEpoch = maxOf(maxEpoch, lastNonUninstallCompletedSeqByExt[null to clean] ?: 0L)
            maxEpoch = maxOf(
                maxEpoch,
                lastNonUninstallCompletedSeqByExt[persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER to clean] ?: 0L,
            )
        }
        return maxEpoch
    }

    private fun latestNonUninstallTimestampIfCurrentLocked(
        owner: String?,
        extensionId: String?,
    ): java.time.Instant? {
        val clean = extensionId?.trim().orEmpty()
        if (clean.isEmpty()) return null
        val latestEpoch = latestNonUninstallEpochLocked(owner, clean)
        if (latestEpoch <= 0L) return null
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val keys = buildList {
            add(normOwner to clean)
            if (normOwner == null || normOwner == persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER) {
                add(null to clean)
                add(persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER to clean)
            }
        }.distinct()
        var best: java.time.Instant? = null
        for (k in keys) {
            val ts = lastNonUninstallTimestampByExt[k] ?: continue
            val tsEpoch = lastNonUninstallTimestampEpochByExt[k] ?: 0L
            if (tsEpoch >= latestEpoch && (best == null || ts.isAfter(best))) {
                best = ts
            }
        }
        return best
    }

    private fun wasNonUninstallCompletedSinceLocked(
        owner: String?,
        extensionId: String?,
        sinceEpoch: Long,
        allowAnyManagerWhenOwnerless: Boolean = false,
    ): Boolean {
        val clean = extensionId?.trim().orEmpty()
        if (clean.isEmpty()) return false
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        if ((lastNonUninstallCompletedSeqByExt[normOwner to clean] ?: 0L) > sinceEpoch) return true
        if (normOwner == null || normOwner == persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER) {
            if ((lastNonUninstallCompletedSeqByExt[null to clean] ?: 0L) > sinceEpoch) return true
        } else if (allowAnyManagerWhenOwnerless) {
            if ((lastNonUninstallCompletedSeqByExt[null to clean] ?: 0L) > sinceEpoch) return true
        }
        if (normOwner == null) {
            if (allowAnyManagerWhenOwnerless) {
                return lastNonUninstallCompletedSeqByExt.any { (k, seq) -> k.second == clean && seq > sinceEpoch }
            }
            return (lastNonUninstallCompletedSeqByExt[persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER to clean] ?: 0L) > sinceEpoch
        }
        return false
    }

    /**
     * R56-P1-2 / R56-P2-4: Marks [socketGen] as ready for live uninstalls ONLY after `onReady` reconnect/roster
     * invalidation has finished AND [socketGen] still matches live `connection.currentHello.value`.
     * Caller MUST hold [hubStorageLock].
     */
    fun markSocketReadyLocked(expectedHubGen: Long, connection: OkHttpHubConnection, socketGen: Long?) {
        if (currentGenLocked() != expectedHubGen || activeLiveConnectionLocked() !== connection) return
        if (socketGen != null && connection.currentHello.value?.generation != socketGen) return
        readySocketGen = socketGen
    }

    /**
     * R56-P1-2 / R56-P2-4: Clears [readySocketGen] when live `connection.currentHello` drops to null or advances,
     * ignoring delayed collector notifications that no longer match live `connection.currentHello.value`.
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
     * R56-P1-5: Called ONLY on actual WebSocket reconnect (`onReady`) under [hubStorageLock] — NOT on ordinary
     * `ManagersEvent` roster updates. Advances [reconnectEpoch] and invalidates ANY undispatched uninstall consent
     * (including concrete-owner detail prompts, resolving pack probes, and queued undispatched DELETEs!) so missed
     * operation events across disconnect can never let stale consent delete a replaced installation!
     */
    fun onSocketReconnectedLocked(expectedHubGen: Long) {
        if (currentGenLocked() != expectedHubGen || isDemoLocked()) return
        reconnectEpoch += 1L
        val m = state.value.extensionMarkets
        val alreadyDispatchedOnWire = m.uninstalling && uninstallDispatchedSeq == uninstallSeq && uninstallSeq > 0L
        if (m.uninstallPrompt != null && !alreadyDispatchedOnWire) {
            uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null; uninstallPackProbeSeq++
            if (m.uninstalling) {
                uninstallJob?.cancel(); uninstallJob = null; uninstallRequireLegacy = false; uninstallSeq++
            }
            state.update { current ->
                current.copy(
                    extensionMarkets = current.extensionMarkets.copy(
                        uninstallPrompt = null,
                        uninstalling = false,
                    ),
                )
            }
        }
    }

    /**
     * R56-P1-4: Returns owner-scoped `upgrade.renameTo` / `upgrade.marketId` destinations from the currently selected
     * extension detail when its ID and owning manager match [extensionId] and [owner], so detail-only rename offers
     * invalidate uninstall prompts even when the merged listing omits the manager and no Market catalog is cached!
     * Caller MUST hold [hubStorageLock].
     */
    private fun selectedDetailUpgradeDestinationsLocked(
        extensionId: String,
        owner: String?,
        currentDefaultOwner: String?,
        allowDefaultFallback: Boolean = false,
    ): List<String> {
        val extSt = state.value.extensions
        val detail = extSt.selectedDetail ?: return emptyList()
        val selId = extSt.selectedExtensionId?.trim().orEmpty()
        val detailId = detail.extension.id.trim()
        if (selId != extensionId && detailId != extensionId) return emptyList()
        val detailOwner = SpatialAssistantGovernanceModel.normalizeManager(
            detail.extension.manager ?: extSt.selectedExtensionManager,
        )
        val normOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        val ownerMatches = when {
            detailOwner != null && normOwner != null -> detailOwner == normOwner
            detailOwner == null && normOwner == null -> true
            detailOwner == null && normOwner != null -> currentDefaultOwner != null && currentDefaultOwner == normOwner
            allowDefaultFallback && detailOwner != null && normOwner == null ->
                currentDefaultOwner != null && detailOwner == currentDefaultOwner
            else -> false
        }
        if (!ownerMatches) return emptyList()
        val up = detail.extension.upgrade ?: return emptyList()
        return listOfNotNull(
            up.renameTo?.trim()?.takeIf { it.isNotEmpty() && it != extensionId },
            up.marketId.trim().takeIf { it.isNotEmpty() && it != extensionId },
        ).distinct()
    }

    /**
     * R55-P1-2 / R56-P1-4: Returns whether any matching install/upgrade completed for [prompt] after [sinceEpoch]
     * (across exact ID, captured `catalogDestinationId`/`knownDestinationIds`, aliases, owner-scoped parity upgrade,
     * owner-scoped selected-detail upgrade, or owner-scoped catalog `renameFrom`). Caller MUST hold [hubStorageLock].
     */
    private fun wasUninstallPromptSupersededSinceLocked(
        prompt: SpatialUninstallPrompt,
        dispatchTargetOwner: String?,
        sinceEpoch: Long,
        currentDefaultOwner: String?,
        includePackMemberDrift: Boolean = true,
    ): Boolean {
        val effOwner = SpatialAssistantGovernanceModel.normalizeManager(dispatchTargetOwner ?: prompt.targetOwner)
        if (resolveUninstallPrimaryIdsLocked(prompt, effOwner, currentDefaultOwner).any { id ->
                wasNonUninstallCompletedSinceLocked(effOwner, id, sinceEpoch)
            }
        ) {
            return true
        }
        if (wasNonUninstallCompletedSinceLocked(effOwner, prompt.catalogDestinationId, sinceEpoch)) return true
        if (prompt.knownDestinationIds.any { dest -> wasNonUninstallCompletedSinceLocked(effOwner, dest, sinceEpoch) }) {
            return true
        }
        if (includePackMemberDrift && packUninstallMembersChangedLocked(
                prompt = prompt,
                owner = effOwner,
                currentDefaultOwner = currentDefaultOwner,
                sinceEpoch = sinceEpoch,
            )
        ) {
            return true
        }
        val cur = state.value
        val extSt = cur.extensions
        if (wasNonUninstallCompletedSinceLocked(effOwner, extSt.renamedAliases[effOwner to prompt.extensionId], sinceEpoch)) {
            return true
        }
        val parityUpgradeDest = cur.hubParity.extensions
            .filter { row ->
                row.id == prompt.extensionId &&
                    extensionMatchesOwner(row.manager, effOwner, currentDefaultOwner)
            }
            .flatMap { row -> listOfNotNull(row.upgrade?.renameTo, row.upgrade?.marketId) }
        if (parityUpgradeDest.any { dest -> wasNonUninstallCompletedSinceLocked(effOwner, dest, sinceEpoch) }) {
            return true
        }
        val detailUpgradeDests = selectedDetailUpgradeDestinationsLocked(
            extensionId = prompt.extensionId,
            owner = effOwner,
            currentDefaultOwner = currentDefaultOwner,
            allowDefaultFallback = prompt.fromMarketCatalog,
        )
        if (detailUpgradeDests.any { dest -> wasNonUninstallCompletedSinceLocked(effOwner, dest, sinceEpoch) }) {
            return true
        }
        if (catalogMatchesOwnerLocked(effOwner, currentDefaultOwner, allowDefaultFallback = prompt.fromMarketCatalog)) {
            val catDests = cur.extensionMarkets.catalog?.extensions.orEmpty()
                .filter { it.renameFrom?.trim() == prompt.extensionId }
                .map { it.id.trim() }
            if (catDests.any { dest -> wasNonUninstallCompletedSinceLocked(effOwner, dest, sinceEpoch) }) {
                return true
            }
        }
        return false
    }

    /**
     * R52-P2-2 / R53-P2-2 / R54-P2-3 / R55-P1-2 / R55-P2-2 / R56-P1-4: Returns whether an undispatched [prompt]
     * (still resolving, already resolved, OR queued for confirmation before DELETE dispatch!) is superseded by a
     * completed non-uninstall install/upgrade across destination IDs, rename-source IDs, aliases, parity
     * `upgrade.renameTo/marketId`, selected-detail `upgrade.renameTo/marketId`, captured `catalogDestinationId`/
     * `knownDestinationIds`, or owner-scoped Market catalog `renameFrom`. Caller MUST hold [hubStorageLock].
     */
    private fun matchesCompletedNonUninstallPromptLocked(
        prompt: SpatialUninstallPrompt,
        completedIds: Set<String>,
        resolvedOwner: String?,
        currentDefaultOwner: String?,
        includePackMemberDrift: Boolean = true,
        allowDefaultFallback: Boolean = prompt.fromMarketCatalog,
    ): Boolean {
        if (completedIds.isEmpty()) return false
        val pOwner = SpatialAssistantGovernanceModel.normalizeManager(prompt.targetOwner)
        // R63-P2-3: Apply strict `null <-> assistant` owner equivalence so an explicit `mgr-a` upgrade never
        // matches an ownerless (`assistant`/legacy) uninstall prompt across manager boundaries!
        val effectivePromptOwner = pOwner ?: if (allowDefaultFallback) currentDefaultOwner else null
        val ownerOk = ownersEquivalentAssistantAlias(effectivePromptOwner, resolvedOwner)
        if (!ownerOk) return false
        if (prompt.extensionId in completedIds) return true
        if (prompt.catalogDestinationId != null && prompt.catalogDestinationId in completedIds) return true
        if (prompt.knownDestinationIds.any { it in completedIds }) return true
        if (includePackMemberDrift && packUninstallMembersChangedLocked(
                prompt = prompt,
                owner = pOwner ?: resolvedOwner,
                currentDefaultOwner = currentDefaultOwner,
                newlyCompletedIds = completedIds,
            )
        ) {
            return true
        }
        val cur = state.value
        val extSt = cur.extensions
        if (extSt.renamedAliases[resolvedOwner to prompt.extensionId]?.let { it in completedIds } == true) return true
        if (extSt.renamedAliases[pOwner to prompt.extensionId]?.let { it in completedIds } == true) return true
        if (cur.hubParity.extensions.any { row ->
                row.id == prompt.extensionId &&
                    extensionMatchesOwner(row.manager, resolvedOwner, currentDefaultOwner) &&
                    (row.upgrade?.renameTo in completedIds || row.upgrade?.marketId in completedIds)
            }
        ) {
            return true
        }
        val effectiveOwnerForDetail = pOwner ?: resolvedOwner
        val detailUpgradeDests = selectedDetailUpgradeDestinationsLocked(
            extensionId = prompt.extensionId,
            owner = effectiveOwnerForDetail,
            currentDefaultOwner = currentDefaultOwner,
            allowDefaultFallback = prompt.fromMarketCatalog,
        )
        if (detailUpgradeDests.any { it in completedIds }) {
            return true
        }
        // R55-P2-2: Only consult cached Market catalog `renameFrom` when `catalogOwner` matches BOTH the prompt's
        // owner and the completed operation's owner — never crossing manager boundaries!
        val effectiveOwnerForCatalog = pOwner ?: resolvedOwner
        val catalogMatchesBoth = catalogMatchesOwnerLocked(
            owner = effectiveOwnerForCatalog,
            currentDefaultOwner = currentDefaultOwner,
            allowDefaultFallback = prompt.fromMarketCatalog,
        ) && (resolvedOwner == null || catalogMatchesOwnerLocked(resolvedOwner, currentDefaultOwner))
        return catalogMatchesBoth && cur.extensionMarkets.catalog?.extensions?.any { ext ->
            ext.renameFrom?.trim() == prompt.extensionId && ext.id.trim() in completedIds
        } == true
    }

    /**
     * R55-P1-2 / R57-P1-1: Evaluates matching completion against `m.uninstallPrompt` BEFORE catalog/alias evidence is
     * cleared! If the prompt is undispatched (resolving, resolved, or queued before DELETE wire dispatch), cancels it
     * and returns true. If DELETE was already dispatched on wire, records `uninstallSeq` in [supersededUninstallSeqs]
     * so any delayed `409 has_dependents` or retryable failure drops obsolete consent cleanly even after catalog clears!
     * Caller MUST hold [hubStorageLock].
     */
    private fun invalidateUndispatchedUninstallPromptIfMatchingLocked(
        completedIds: Set<String>,
        resolvedOwner: String?,
        currentDefaultOwner: String?,
    ): Boolean {
        val m = state.value.extensionMarkets
        val curPrompt = m.uninstallPrompt ?: return false
        val alreadyDispatchedOnWire = m.uninstalling && uninstallDispatchedSeq == uninstallSeq && uninstallSeq > 0L
        val allowDefaultFallback = curPrompt.fromMarketCatalog && !alreadyDispatchedOnWire
        val matchesTarget = matchesCompletedNonUninstallPromptLocked(
            prompt = curPrompt,
            completedIds = completedIds,
            resolvedOwner = resolvedOwner,
            currentDefaultOwner = currentDefaultOwner,
            includePackMemberDrift = false,
            allowDefaultFallback = allowDefaultFallback,
        )
        val matchesMemberDrift = !matchesTarget && matchesCompletedNonUninstallPromptLocked(
            prompt = curPrompt,
            completedIds = completedIds,
            resolvedOwner = resolvedOwner,
            currentDefaultOwner = currentDefaultOwner,
            includePackMemberDrift = true,
            allowDefaultFallback = allowDefaultFallback,
        )
        if (!matchesTarget && !matchesMemberDrift) {
            return false
        }
        if (alreadyDispatchedOnWire) {
            // R60-P2-9: Only record target supersession in `supersededUninstallSeqs`; pack-member-only drift goes to
            // `packMemberDriftedUninstallSeqs` so it never suppresses genuine HTTP 200 pack target eviction/warnings!
            if (matchesTarget) {
                supersededUninstallSeqs.add(uninstallSeq)
                val prevSupEpoch = supersededInstallEpochByUninstallSeq[uninstallSeq] ?: 0L
                supersededInstallEpochByUninstallSeq[uninstallSeq] = maxOf(prevSupEpoch, nonUninstallCompletionEpochSeq)
            } else {
                packMemberDriftedUninstallSeqs.add(uninstallSeq)
            }
            return false
        }
        uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null; uninstallPackProbeSeq++
        if (m.uninstalling) {
            uninstallJob?.cancel(); uninstallJob = null; uninstallRequireLegacy = false; uninstallSeq++
        }
        return true
    }

    private fun completeOperationSucceededLocked(
        op: ExtensionOperation,
        hubGen: Long,
        fallbackOwner: String?,
        isUpgrade: Boolean,
    ): SucceededCompletionAction {
        val m = state.value.extensionMarkets
        val warnings = op.warnings.orEmpty().filter(String::isNotBlank)
        val notice = when {
            op.kind == "uninstall" -> SpatialMarketNoticeKind.Uninstalled
            isUpgrade || op.kind == "upgrade" -> SpatialMarketNoticeKind.Upgraded
            else -> SpatialMarketNoticeKind.Installed
        }
        val effectiveExtId = op.extension.trim().ifBlank {
            m.previewUpgradeOf?.trim().orEmpty().ifBlank { m.previewTargetId?.trim().orEmpty() }
        }
        val isUninstall = op.kind == "uninstall" && effectiveExtId.isNotBlank()
        val currentDefaultOwner = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
        val resolvedOwner = SpatialAssistantGovernanceModel.normalizeManager(op.manager)
            ?: SpatialAssistantGovernanceModel.normalizeManager(fallbackOwner)
            ?: currentDefaultOwner
        val mutatedIds = listOfNotNull(
            op.extension.trim().takeIf(String::isNotEmpty),
            m.previewUpgradeOf?.trim()?.takeIf(String::isNotEmpty),
            m.previewTargetId?.trim()?.takeIf(String::isNotEmpty),
        ).distinct()
        var clearStaleUninstallPrompt = false
        if (isUninstall) {
            notifyExtensionUninstalled(hubGen, effectiveExtId, resolvedOwner)
        } else if (effectiveExtId.isNotBlank()) {
            recordPositiveExtensionObservationLocked(hubGen, resolvedOwner, effectiveExtId)
            recordNonUninstallCompletionLocked(hubGen, resolvedOwner, mutatedIds)
            recordNonUninstallTimestampLocked(hubGen, resolvedOwner, mutatedIds, op)
            // R52-P2-2 / R53-P2-2 / R54-P2-3 / R55-P1-2: Invalidate ANY matching undispatched uninstallPrompt
            // (resolving, resolved, OR queued before wire DELETE dispatch!) across destination, rename-source,
            // aliases, parity upgrade, and owner-scoped catalog rename destinations!
            clearStaleUninstallPrompt = invalidateUndispatchedUninstallPromptIfMatchingLocked(
                completedIds = mutatedIds.toSet(),
                resolvedOwner = resolvedOwner,
                currentDefaultOwner = currentDefaultOwner,
            )
        }
        onExtensionRowMutatedLocked(hubGen)
        activeOperationIsLegacy = false
        clearObservedConsentPreviewIdLocked()
        val catalogOwnerNorm = SpatialAssistantGovernanceModel.normalizeManager(m.catalogOwner)
        val catalogWasInFlight = m.catalogLoading || catalogJob?.isActive == true
        val affectsCatalog = resolvedOwner == null || catalogOwnerNorm == null || catalogOwnerNorm == resolvedOwner || catalogWasInFlight
        val hadCatalogOrLoading = m.catalog != null || catalogWasInFlight
        if (affectsCatalog && hadCatalogOrLoading) {
            catalogJob?.cancel(); catalogJob = null; catalogSeq++
        }
        val shouldRefreshCatalog = !isDemoLocked() && affectsCatalog && (hadCatalogOrLoading || m.activeTab == SpatialExtensionsTab.Market)
        state.update { current ->
            val nextAliases = if (isUninstall || !isUpgrade) {
                pruneRenamedAliasesForRemoved(current.extensions.renamedAliases, setOf(effectiveExtId), resolvedOwner)
            } else {
                current.extensions.renamedAliases
            }
            current.copy(
                hubParity = if (isUninstall) {
                    current.hubParity.copy(
                        extensions = filterRemovedExtensionsForOwner(
                            extensions = current.hubParity.extensions,
                            removedIds = setOf(effectiveExtId),
                            targetOwner = resolvedOwner,
                            currentDefaultOwner = currentDefaultOwner,
                        ),
                    )
                } else {
                    current.hubParity
                },
                extensions = if (nextAliases !== current.extensions.renamedAliases) {
                    current.extensions.copy(renamedAliases = nextAliases)
                } else {
                    current.extensions
                },
                extensionMarkets = current.extensionMarkets.copy(
                    // R44-P2-5: Clear stale cached catalog on ALL successful install/upgrade/uninstall completions
                    // affecting the catalog so already-completed Install/Upgrade buttons never remain actionable if
                    // the replacement catalog GET is slow or fails!
                    catalog = if (affectsCatalog) null else current.extensionMarkets.catalog,
                    catalogLoading = if (shouldRefreshCatalog) true else current.extensionMarkets.catalogLoading,
                    previewing = false,
                    committingPreview = false,
                    cancelingOperation = false,
                    activePreview = null,
                    previewConsentToken = 0L,
                    previewLegacyAllowed = false,
                    activeOperation = null,
                    activeOperationOwner = null,
                    previewTargetMarket = null,
                    previewTargetId = null,
                    previewUpgradeOf = null,
                    previewTargetOwner = null,
                    uninstalling = if (clearStaleUninstallPrompt) false else current.extensionMarkets.uninstalling,
                    uninstallPrompt = if (clearStaleUninstallPrompt) null else current.extensionMarkets.uninstallPrompt,
                    removalWarnings = if (warnings.isNotEmpty()) {
                        SpatialRemovalWarningsNotice(op.name ?: effectiveExtId, warnings)
                    } else {
                        current.extensionMarkets.removalWarnings
                    },
                    feedback = SpatialMarketFeedback(noticeKind = notice),
                ),
            )
        }
        return SucceededCompletionAction(
            isUninstall = isUninstall,
            extensionId = effectiveExtId,
            mutatedExtensionIds = mutatedIds,
            resolvedOwner = resolvedOwner,
            shouldRefreshCatalog = shouldRefreshCatalog,
        )
    }

    private fun finishOperationSucceededPostLock(
        hubGen: Long,
        action: SucceededCompletionAction,
    ) {
        if (!action.isUninstall) {
            action.mutatedExtensionIds.forEach { extId ->
                notifyExtensionMutated(hubGen, extId, action.resolvedOwner)
            }
        }
        onExtensionsChanged(hubGen)
        if (action.shouldRefreshCatalog) {
            refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
        }
    }

    /**
     * R42-P2-6 / R43-P2-2 / R43-P2-3 / R43-P2-4: Reconciles live server-pushed `ExtensionOperationEvent` updates
     * against the tracked Market operation so terminal completions/cancellations and missing-preview consent prompts
     * reconcile identically to polled operations while preserving in-flight retry handoffs!
     */
    fun onExtensionOperationEvent(
        operation: ExtensionOperation,
        manager: String?,
        expectedHubGen: Long? = null,
    ): SpatialMarketOperationEventResult {
        var completionAction: SucceededCompletionAction? = null
        var completionHubGen = 0L
        var remoteReloadDetails: List<Triple<Long, String, String?>> = emptyList()
        var remoteRefreshCatalogHubGen: Long? = null
        var uninstallEvictionSuperseded = false
        var ambiguousUninstallVerifyReqs: List<Triple<String, String?, Long>> = emptyList()
        var ambiguousUninstallVerifyHadDetail: Set<String> = emptySet()
        var ambiguousUninstallVerifyHubGen = 0L
        var ambiguousUninstallVerifyPromptSeq = 0L
        var ambiguousUninstallVerifyPromptToken = 0L
        var ambiguousUninstallVerifyExtName = ""
        var ambiguousUninstallVerifyWarnings: List<String> = emptyList()
        var ambiguousUninstallVerifyPrompt: SpatialUninstallPrompt? = null
        var ambiguousUninstallVerifyStartEpoch = 0L
        var ambiguousUninstallVerifyDedupKey: Pair<String?, String>? = null
        var ambiguousUninstallVerifyApi: ExtensionManagement? = null
        var ambiguousUninstallVerifyConn: OkHttpHubConnection? = null
        var ambiguousUninstallVerifyScope: CoroutineScope? = null
        var needsConsentFetch: Triple<ExtensionOperation, String?, Long>? = null
        var needsConsentExpectedPreviewId: String? = null
        var needsConsentApi: ExtensionManagement? = null
        var needsConsentConn: OkHttpHubConnection? = null
        var needsConsentScope: CoroutineScope? = null
        var resumeRunningPoll: Triple<ExtensionOperation, String?, Long>? = null
        var resumeRunningLegacyOrigin = false
        var resumeRunningApi: ExtensionManagement? = null
        var resumeRunningConn: OkHttpHubConnection? = null
        var resumeRunningScope: CoroutineScope? = null
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return SpatialMarketOperationEventResult()
            val m = state.value.extensionMarkets
            val activeOp = m.activeOperation
            val eventOwner = SpatialAssistantGovernanceModel.normalizeManager(manager ?: operation.manager)
            val currentDefault = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = isDemoLocked())
            val trackedMatches = if (activeOp != null && activeOp.id == operation.id) {
                val opOwner = SpatialAssistantGovernanceModel.normalizeManager(
                    m.activeOperationOwner ?: activeOp.manager ?: m.previewTargetOwner,
                )
                when {
                    opOwner == null || eventOwner == null ->
                        opOwner == null || eventOwner == null || opOwner == currentDefault || opOwner == "assistant"
                    else -> opOwner == eventOwner
                }
            } else {
                false
            }
            if (!trackedMatches) {
                val resolvedRemoteOwnerAll = eventOwner ?: if (currentDefault != null || hasMultiManagerSignalsLocked()) {
                    "assistant"
                } else {
                    null
                }
                val opIdClean = operation.id.trim()
                if (opIdClean.isNotEmpty()) {
                    if (operation.active) {
                        // R76-P2-5 / R77-P2-1: Use `null <-> assistant` alias-aware lookup so a manager-discovery
                        // transition preserves the earliest `(nonUninstallEpoch, positiveObsSeq)` while backfilling
                        // any previously omitted `startedAtIso` from a subsequent Running event!
                        val incomingStartedAt = operation.startedAt.trim().takeIf(String::isNotEmpty)
                        val existingStart = lookupObservedOperationStartEntryLocked(resolvedRemoteOwnerAll, opIdClean)
                        if (existingStart == null) {
                            putBoundedLocked(
                                observedOperationStartByKey,
                                resolvedRemoteOwnerAll to opIdClean,
                                ObservedOperationStart(
                                    nonUninstallEpoch = nonUninstallCompletionEpochSeq,
                                    positiveObsSeq = nextPositiveObsSeqLocked(hubGen),
                                    startedAtIso = incomingStartedAt,
                                ),
                            )
                        } else if (existingStart.second.startedAtIso == null && incomingStartedAt != null) {
                            putBoundedLocked(
                                observedOperationStartByKey,
                                existingStart.first,
                                existingStart.second.copy(startedAtIso = incomingStartedAt),
                            )
                        }
                    } else if (operation.state == ExtensionOperation.Failed || operation.state == ExtensionOperation.Canceled) {
                        lookupObservedOperationStartLocked(resolvedRemoteOwnerAll, opIdClean, remove = true)
                        pruneOwnerNonUninstallMarksLocked()
                    }
                }
                // R46-P2-10 / R47-P1-1 / R47-P2-6 / R47-P2-10 / R59-P2-8 / R60-P2-10 / R60-P2-11: Remote terminal
                // `Succeeded` operations invalidate affected catalogs and reconcile details, while checking operation
                // start watermarks, timestamps, bounded completed local uninstalls, and non-destructive GET verification
                // for ambiguous unobserved/untimestamped uninstalls after prior installs!
                if (operation.state == ExtensionOperation.Succeeded) {
                    val resolvedRemoteOwner = resolvedRemoteOwnerAll
                    val opStart = opIdClean.takeIf(String::isNotEmpty)?.let {
                        lookupObservedOperationStartLocked(resolvedRemoteOwner, it, remove = true)
                    }
                    val remoteExtId = operation.extension.trim()
                    val isRemoteUninstall = operation.kind == "uninstall" && remoteExtId.isNotEmpty()
                    val remoteOpDedupKey = if (isRemoteUninstall && opIdClean.isNotEmpty()) {
                        resolvedRemoteOwner to opIdClean
                    } else {
                        null
                    }
                    if (remoteOpDedupKey != null && isRemoteUninstallOpDedupedLocked(resolvedRemoteOwner, opIdClean)) {
                        return SpatialMarketOperationEventResult(uninstallEvictionSuperseded = true)
                    }
                    val extStForRemote = state.value.extensions
                    val selOwnerForRemote = SpatialAssistantGovernanceModel.normalizeManager(
                        extStForRemote.selectedDetail?.extension?.manager ?: extStForRemote.selectedExtensionManager,
                    )
                    val selOwnerMatchesRemote = selOwnerForRemote == null ||
                        resolvedRemoteOwner == null ||
                        selOwnerForRemote == resolvedRemoteOwner
                    val remoteRemovedIds = if (isRemoteUninstall) {
                        val canonicalSelectedId = extStForRemote
                            .takeIf { selOwnerMatchesRemote && it.selectedExtensionId == remoteExtId }
                            ?.selectedDetail
                            ?.extension
                            ?.id
                            ?.trim()
                            ?.takeIf(String::isNotEmpty)
                        // R50-P1-2: Under `identity.go:26-37`, an exact installed extension matching `remoteExtId` on
                        // `resolvedRemoteOwner` takes precedence over any historical alias mapping!
                        val remoteExtInstalledExactly = state.value.hubParity.extensions.any { row ->
                            row.id == remoteExtId &&
                                extensionMatchesOwner(row.manager, resolvedRemoteOwner, currentDefault)
                        }
                        val aliasCanonicalId = if (remoteExtInstalledExactly) {
                            null
                        } else {
                            extStForRemote.renamedAliases[resolvedRemoteOwner to remoteExtId]
                                ?: extStForRemote.renamedAliases[null to remoteExtId].takeIf { resolvedRemoteOwner == null }
                                ?: if (resolvedRemoteOwner == null) {
                                    extStForRemote.renamedAliases.entries.firstOrNull { it.key.second == remoteExtId }?.value
                                } else {
                                    null
                                }
                        }
                        listOfNotNull(remoteExtId, canonicalSelectedId, aliasCanonicalId).distinct()
                    } else {
                        emptyList()
                    }
                    val remoteRemovedSet = remoteRemovedIds.toSet()
                    if (!isRemoteUninstall && remoteExtId.isNotEmpty()) {
                        // R51-P1-3 / R55-P1-2 / R58-F3 / R59-P2-8 / R60-P2-10: Record positive install/upgrade
                        // observation, non-uninstall completion watermark, and shared operation timestamp!
                        recordPositiveExtensionObservationLocked(hubGen, resolvedRemoteOwner, remoteExtId)
                        recordNonUninstallCompletionLocked(hubGen, resolvedRemoteOwner, listOf(remoteExtId))
                        recordNonUninstallTimestampLocked(hubGen, resolvedRemoteOwner, listOf(remoteExtId), operation)
                    }
                    val catalogOwnerNorm = SpatialAssistantGovernanceModel.normalizeManager(m.catalogOwner)
                    val catalogWasInFlight = m.catalogLoading || catalogJob?.isActive == true
                    val affectsCatalog = resolvedRemoteOwner == null ||
                        catalogOwnerNorm == null ||
                        catalogOwnerNorm == resolvedRemoteOwner ||
                        catalogWasInFlight
                    val hadCatalogOrLoading = m.catalog != null || catalogWasInFlight
                    val alreadyDispatchedForRemote = isRemoteUninstall &&
                        m.uninstalling &&
                        uninstallDispatchedSeq == uninstallSeq &&
                        uninstallSeq > 0L
                    val promptMatchedForRemote = isRemoteUninstall && m.uninstallPrompt?.let { prompt ->
                        val pOwner = SpatialAssistantGovernanceModel.normalizeManager(prompt.targetOwner)
                        val effectivePromptOwner = pOwner ?: if (!alreadyDispatchedForRemote && prompt.fromMarketCatalog) currentDefault else null
                        val ownerOk = ownersEquivalentAssistantAlias(effectivePromptOwner, resolvedRemoteOwner)
                        // R73-P2-1: Match canonical WS-first uninstalls against owner-scoped resolved primary IDs
                        // (including validated dispatch-time identities) so canonical WS events attach to the active
                        // sequence and never duplicate notifications on subsequent HTTP 200!
                        val promptPrimaryIds = resolveUninstallPrimaryIdsLocked(
                            prompt = prompt,
                            dispatchTargetOwner = effectivePromptOwner,
                            currentDefaultOwner = currentDefault,
                        ) + if (alreadyDispatchedForRemote) activeUninstallPrimaryIdsBySeq[uninstallSeq].orEmpty() else emptySet()
                        ownerOk && promptPrimaryIds.any { it in remoteRemovedSet }
                    } == true
                    val opTimeForOrder = SpatialAssistantGovernanceModel.parseOperationOrderInstant(
                        operation = operation,
                        fallbackStartedAt = opStart?.startedAtIso,
                        preferCompletionTime = false,
                    )
                    val explicitOpStartInstant = listOf(operation.startedAt, opStart?.startedAtIso).firstNotNullOfOrNull { raw ->
                        val clean = raw?.trim().orEmpty()
                        if (clean.isEmpty()) null else runCatching { java.time.Instant.parse(clean) }.getOrNull()
                    }
                    val localStartMark = if (promptMatchedForRemote && alreadyDispatchedForRemote) {
                        activeLocalUninstallStartBySeq[uninstallSeq]
                    } else {
                        null
                    }
                    pruneExpiredCompletedLocalUninstallsLocked()
                    val consumedCompletedLocalVerifyIds = mutableListOf<String>()
                    val distinctNewerRemoteIds = HashSet<String>()
                    val effectiveRemoteRemovedIds = if (isRemoteUninstall) {
                        remoteRemovedIds.filterNot { candidateId ->
                            val isMatchingDispatchedLocal = promptMatchedForRemote && alreadyDispatchedForRemote
                            val latestInstallEpoch = latestNonUninstallEpochLocked(resolvedRemoteOwner, candidateId)
                            val effectiveSupersedingInstallEpoch = maxOf(
                                latestInstallEpoch,
                                if (isMatchingDispatchedLocal) supersededInstallEpochByUninstallSeq[uninstallSeq] ?: 0L else 0L,
                            )
                            val canonicalRevertedObsSeq = if (isMatchingDispatchedLocal) {
                                canonicalRevertedObsSeqByUninstallSeq[uninstallSeq]
                            } else {
                                null
                            }
                            val localTargetSupersededForCandidate = isMatchingDispatchedLocal && (
                                (uninstallSeq in supersededUninstallSeqs) ||
                                    (localStartMark != null && latestInstallEpoch > localStartMark.first)
                                )
                            val latestCurrentInstallTs = if (localTargetSupersededForCandidate) {
                                latestNonUninstallTimestampIfCurrentLocked(resolvedRemoteOwner, candidateId)
                            } else {
                                null
                            }
                            // R74-P2-1 / R75-P2-1: When a matching local DELETE was superseded by a subsequent
                            // reinstall or canonical revert, a demonstrably newer distinct remote uninstall — proven
                            // either by an observed start strictly postdating BOTH any superseding install epoch AND
                            // any listing canonical-revert observation seq, OR by an explicit `startedAt` strictly
                            // after the latest reinstall timestamp (with no canonical revert) — takes precedence!
                            val postdatesSupersedingInstall = localStartMark != null &&
                                opStart != null &&
                                (effectiveSupersedingInstallEpoch <= localStartMark.first || opStart.nonUninstallEpoch >= effectiveSupersedingInstallEpoch)
                            val postdatesCanonicalRevert = opStart != null &&
                                (canonicalRevertedObsSeq == null || opStart.positiveObsSeq > canonicalRevertedObsSeq)
                            val newerThanSupersededLocalByStart = localTargetSupersededForCandidate &&
                                opStart != null &&
                                localStartMark != null &&
                                postdatesSupersedingInstall &&
                                postdatesCanonicalRevert &&
                                (canonicalRevertedObsSeq != null || opStart.nonUninstallEpoch > localStartMark.first)
                            val newerThanSupersededLocalByTimestamp = localTargetSupersededForCandidate &&
                                localStartMark != null &&
                                latestInstallEpoch > localStartMark.first &&
                                canonicalRevertedObsSeq == null &&
                                explicitOpStartInstant != null &&
                                latestCurrentInstallTs != null &&
                                explicitOpStartInstant.isAfter(latestCurrentInstallTs)
                            val isDistinctNewerRemoteAfterLocalSupersession =
                                newerThanSupersededLocalByStart || newerThanSupersededLocalByTimestamp
                            if (isDistinctNewerRemoteAfterLocalSupersession) {
                                distinctNewerRemoteIds.add(candidateId)
                            }
                            val supersededByOpStart = opStart != null && (
                                wasNonUninstallCompletedSinceLocked(
                                    owner = resolvedRemoteOwner,
                                    extensionId = candidateId,
                                    sinceEpoch = opStart.nonUninstallEpoch,
                                    allowAnyManagerWhenOwnerless = false,
                                ) || hasCanonicalRevertAfterLocked(
                                    owner = resolvedRemoteOwner,
                                    extensionId = candidateId,
                                    sinceObsSeq = opStart.positiveObsSeq,
                                ) || ((!isMatchingDispatchedLocal || isDistinctNewerRemoteAfterLocalSupersession) && earliestNonUninstallObsSeqAfterLocked(
                                    owner = resolvedRemoteOwner,
                                    sinceEpoch = opStart.nonUninstallEpoch,
                                    allowAnyManagerWhenOwnerless = false,
                                )?.let { markObs ->
                                    hasPostInstallPositiveObservationLocked(
                                        owner = resolvedRemoteOwner,
                                        extensionId = candidateId,
                                        sinceObsSeq = markObs,
                                        currentDefaultOwner = currentDefault,
                                        allowAnyManagerWhenOwnerless = false,
                                    )
                                } == true)
                                )
                            // R62-P2-3: For our own matching dispatched local DELETE, require target-specific
                            // supersession so an unrelated upgrade + mid-DELETE listing NEVER suppresses matching
                            // WS uninstall success or drops its cleanup warnings!
                            val supersededByDispatchedLocal = localTargetSupersededForCandidate &&
                                !isDistinctNewerRemoteAfterLocalSupersession
                            val supersededByTimestamp = opTimeForOrder != null && (
                                isLocalTimestampSupersededLocked(resolvedRemoteOwner, candidateId, opTimeForOrder) ||
                                    defaultManagerDiscovery?.isUninstallTimestampSupersededLocked(
                                    currentHubGen = hubGen,
                                    owner = resolvedRemoteOwner,
                                    extensionId = candidateId,
                                    opTimestamp = opTimeForOrder,
                                ) == true || (
                                    manager.isNullOrBlank() && defaultManagerDiscovery?.isUninstallTimestampSupersededLocked(
                                        currentHubGen = hubGen,
                                        owner = null,
                                        extensionId = candidateId,
                                        opTimestamp = opTimeForOrder,
                                        exactOwnerOnly = true,
                                    ) == true
                                    )
                                )
                            // R64-P2-2: Even when a local DELETE #2 is currently active, an untimestamped WS event
                            // (`opStart == null && opTimeForOrder == null`) matching a prior un-WS'd DELETE #1 within
                            // 30s (with a subsequent reinstall) is ambiguous between DELETE #1's delayed WS and
                            // DELETE #2's genuine WS — defer attribution & eviction to owner-pinned GET verification
                            // so HTTP 403 on DELETE #2 NEVER clears its prompt or displays stale DELETE #1 warnings,
                            // while GET 404 confirms genuine DELETE #2 removal & preserves its warnings!
                            val matchedCompletedEntry = if (opStart == null && opTimeForOrder == null) {
                                val exactKey = resolvedRemoteOwner to candidateId
                                val exactVal = recentCompletedLocalUninstalls[exactKey]
                                when {
                                    exactVal != null -> exactKey to exactVal
                                    resolvedRemoteOwner == null -> recentCompletedLocalUninstalls[
                                        persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER to candidateId,
                                    ]?.let { (persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER to candidateId) to it }
                                    resolvedRemoteOwner == persona.core.contracts.api.ManagerRoster.ASSISTANT_MANAGER ->
                                        recentCompletedLocalUninstalls[null to candidateId]?.let { (null to candidateId) to it }
                                    else -> null
                                }
                            } else {
                                null
                            }
                            val completedLocalRec = matchedCompletedEntry?.second
                            val supersededByCompletedLocal = completedLocalRec != null && (
                                wasNonUninstallCompletedSinceLocked(
                                    owner = resolvedRemoteOwner,
                                    extensionId = candidateId,
                                    sinceEpoch = completedLocalRec.startNonUninstallEpoch,
                                    allowAnyManagerWhenOwnerless = false,
                                ) || earliestNonUninstallObsSeqAfterLocked(
                                    owner = resolvedRemoteOwner,
                                    sinceEpoch = completedLocalRec.startNonUninstallEpoch,
                                    allowAnyManagerWhenOwnerless = false,
                                )?.let { markObs ->
                                    hasPostInstallPositiveObservationLocked(
                                        owner = resolvedRemoteOwner,
                                        extensionId = candidateId,
                                        sinceObsSeq = markObs,
                                        currentDefaultOwner = currentDefault,
                                        allowAnyManagerWhenOwnerless = false,
                                    )
                                } == true || hasPostInstallPositiveObservationLocked(
                                    owner = resolvedRemoteOwner,
                                    extensionId = candidateId,
                                    sinceObsSeq = completedLocalRec.completedObsSeq,
                                    currentDefaultOwner = currentDefault,
                                    allowAnyManagerWhenOwnerless = false,
                                )
                                )
                            // R61-P2-9: Consume one-shot completed-local-uninstall evidence on match AND schedule
                            // owner-pinned presence verification whenever suppression rests solely on ambiguous
                            // completed-local evidence so subsequent genuine removals are NEVER suppressed!
                            if (matchedCompletedEntry != null) {
                                recentCompletedLocalUninstalls.remove(matchedCompletedEntry.first)
                                pruneOwnerNonUninstallMarksLocked()
                            }
                            val definitelySuperseded = supersededByOpStart || supersededByDispatchedLocal || supersededByTimestamp
                            if (!definitelySuperseded && supersededByCompletedLocal) {
                                consumedCompletedLocalVerifyIds.add(candidateId)
                            }
                            definitelySuperseded || supersededByCompletedLocal
                        }
                    } else {
                        emptyList()
                    }
                    if (consumedCompletedLocalVerifyIds.isNotEmpty() && !isDemoLocked()) {
                        val verifyApiLocked = activeApiLocked(hubGen)
                        ambiguousUninstallVerifyHubGen = hubGen
                        ambiguousUninstallVerifyApi = verifyApiLocked
                        ambiguousUninstallVerifyConn = activeLiveConnectionLocked()
                        ambiguousUninstallVerifyScope = activeScopeLocked() ?: defaultScope
                        if (verifyApiLocked != null && remoteOpDedupKey != null) {
                            inFlightAmbiguousVerifyOpIds.add(remoteOpDedupKey)
                            ambiguousUninstallVerifyDedupKey = remoteOpDedupKey
                        }
                        val hadSet = HashSet<String>()
                        ambiguousUninstallVerifyReqs = consumedCompletedLocalVerifyIds.map { cid ->
                            if (isMatchingDetailLoadedLocked(resolvedRemoteOwner, cid)) hadSet.add(cid)
                            Triple(cid, resolvedRemoteOwner, nextPositiveObsSeqLocked(hubGen))
                        }
                        ambiguousUninstallVerifyHadDetail = hadSet
                        if (promptMatchedForRemote && alreadyDispatchedForRemote) {
                            val activePrompt = m.uninstallPrompt
                            val wsWarnings = operation.warnings.orEmpty().filter(String::isNotBlank)
                            ambiguousUninstallVerifyPromptSeq = uninstallSeq
                            ambiguousUninstallVerifyPromptToken = activePrompt.promptToken
                            ambiguousUninstallVerifyExtName = activePrompt.extensionName
                            ambiguousUninstallVerifyWarnings = wsWarnings
                            ambiguousUninstallVerifyPrompt = activePrompt
                            ambiguousUninstallVerifyStartEpoch = activeLocalUninstallStartBySeq[uninstallSeq]?.first
                                ?: nonUninstallCompletionEpochSeq
                        }
                    }
                    val effectiveRemoteRemovedSet = effectiveRemoteRemovedIds.toSet()
                    // R75-P2-2 / R76-P2-3 / R76-P2-4: Record EVERY processed terminal remote uninstall operation ID
                    // (whether applied, suppressed as stale, or deferred to GET verification) so duplicate replays
                    // can never re-notify, bypass in-flight verification, or lose consumed observed-start metadata!
                    if (remoteOpDedupKey != null) {
                        putBoundedLocked(handledRemoteUninstallOpIds, remoteOpDedupKey, Unit, maxSize = 64)
                    }
                    uninstallEvictionSuperseded = isRemoteUninstall &&
                        remoteRemovedIds.isNotEmpty() &&
                        effectiveRemoteRemovedIds.isEmpty()
                    if (!uninstallEvictionSuperseded) {
                        onExtensionRowMutatedLocked(hubGen)
                    }
                    val shouldInvalidateCatalog = affectsCatalog && !uninstallEvictionSuperseded
                    if (shouldInvalidateCatalog && hadCatalogOrLoading) {
                        catalogJob?.cancel(); catalogJob = null; catalogRequireLegacy = false; catalogSeq++
                    }
                    val shouldRefreshRemoteCatalog = !isDemoLocked() &&
                        shouldInvalidateCatalog &&
                        (m.activeTab == SpatialExtensionsTab.Market || catalogWasInFlight)
                    val localSeqAttributedRemovedSet = effectiveRemoteRemovedSet - distinctNewerRemoteIds
                    val clearRemotePrompt = if (isRemoteUninstall) {
                        if (promptMatchedForRemote && alreadyDispatchedForRemote && localSeqAttributedRemovedSet.isNotEmpty()) {
                            // R58-F10: Track our own WS-first uninstall observation separately from non-uninstall
                            // supersession so HTTP 200 deduplicates eviction while still publishing cleanup warnings!
                            wsObservedUninstallSeqs.add(uninstallSeq)
                            wsObservedUninstallRemovedIdsBySeq[uninstallSeq] =
                                wsObservedUninstallRemovedIdsBySeq[uninstallSeq].orEmpty() + localSeqAttributedRemovedSet
                            val wsWarnings = operation.warnings.orEmpty().filter(String::isNotBlank)
                            if (wsWarnings.isNotEmpty()) {
                                wsObservedUninstallWarningsBySeq[uninstallSeq] = wsWarnings
                            }
                        }
                        val matched = !alreadyDispatchedForRemote && promptMatchedForRemote && effectiveRemoteRemovedSet.isNotEmpty()
                        if (matched) {
                            uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null; uninstallPackProbeSeq++
                            if (m.uninstalling) {
                                uninstallJob?.cancel(); uninstallJob = null; uninstallRequireLegacy = false; uninstallSeq++
                            }
                        }
                        matched
                    } else {
                        // R51-P1-3 / R53-P2-2 / R54-P2-3 / R55-P1-2: Remote install/upgrade Succeeded supersedes ANY
                        // matching undispatched uninstallPrompt (resolving, resolved, OR queued before wire dispatch!)
                        invalidateUndispatchedUninstallPromptIfMatchingLocked(
                            completedIds = setOf(remoteExtId).filter(String::isNotBlank).toSet(),
                            resolvedOwner = resolvedRemoteOwner,
                            currentDefaultOwner = currentDefault,
                        )
                    }
                    if (isRemoteUninstall) {
                        effectiveRemoteRemovedIds.forEach { removedId ->
                            if (promptMatchedForRemote && alreadyDispatchedForRemote && removedId !in distinctNewerRemoteIds) {
                                if (!wasRemovedIdAlreadyNotifiedForSeqLocked(uninstallSeq, removedId)) {
                                    recordNotifiedRemovedIdLocked(uninstallSeq, removedId)
                                    notifyExtensionUninstalled(hubGen, removedId, resolvedRemoteOwner)
                                }
                            } else {
                                notifyExtensionUninstalled(hubGen, removedId, resolvedRemoteOwner)
                            }
                        }
                    }
                    val shouldEvictRemoteUninstall = isRemoteUninstall && effectiveRemoteRemovedSet.isNotEmpty()
                    val shouldPruneRemoteAliases = shouldEvictRemoteUninstall || (operation.kind == "install" && remoteExtId.isNotEmpty())
                    if (shouldInvalidateCatalog || shouldEvictRemoteUninstall || clearRemotePrompt || shouldPruneRemoteAliases) {
                        val pruneIds = if (shouldEvictRemoteUninstall) effectiveRemoteRemovedSet else setOf(remoteExtId)
                        state.update { current ->
                            val nextAliases = if (shouldPruneRemoteAliases) {
                                pruneRenamedAliasesForRemoved(current.extensions.renamedAliases, pruneIds, resolvedRemoteOwner)
                            } else {
                                current.extensions.renamedAliases
                            }
                            current.copy(
                                hubParity = if (shouldEvictRemoteUninstall) {
                                    current.hubParity.copy(
                                        extensions = filterRemovedExtensionsForOwner(
                                            extensions = current.hubParity.extensions,
                                            removedIds = effectiveRemoteRemovedSet,
                                            targetOwner = resolvedRemoteOwner,
                                            currentDefaultOwner = currentDefault,
                                        ),
                                    )
                                } else {
                                    current.hubParity
                                },
                                extensions = if (nextAliases !== current.extensions.renamedAliases) {
                                    current.extensions.copy(renamedAliases = nextAliases)
                                } else {
                                    current.extensions
                                },
                                extensionMarkets = current.extensionMarkets.copy(
                                    catalog = if (shouldInvalidateCatalog) null else current.extensionMarkets.catalog,
                                    catalogLoading = if (shouldRefreshRemoteCatalog) true else current.extensionMarkets.catalogLoading,
                                    uninstalling = if (clearRemotePrompt) false else current.extensionMarkets.uninstalling,
                                    uninstallPrompt = if (clearRemotePrompt) null else current.extensionMarkets.uninstallPrompt,
                                ),
                            )
                        }
                    }
                    if (!isRemoteUninstall && remoteExtId.isNotEmpty()) {
                        val selExt = state.value.extensions
                        val selOwnerNow = SpatialAssistantGovernanceModel.normalizeManager(
                            selExt.selectedDetail?.extension?.manager ?: selExt.selectedExtensionManager,
                        )
                        val selOwnerMatchesNow = selOwnerNow == null ||
                            resolvedRemoteOwner == null ||
                            selOwnerNow == resolvedRemoteOwner
                        val renamedSelectedId = if (operation.kind == "upgrade") {
                            selExt.selectedExtensionId?.takeIf { selId ->
                                val bothExactInstalled = state.value.hubParity.extensions.any { row ->
                                    row.id == selId && extensionMatchesOwner(row.manager, resolvedRemoteOwner, currentDefault)
                                } && state.value.hubParity.extensions.any { row ->
                                    row.id == remoteExtId && extensionMatchesOwner(row.manager, resolvedRemoteOwner, currentDefault)
                                }
                                selOwnerMatchesNow &&
                                    selId != remoteExtId &&
                                    !bothExactInstalled &&
                                    selExt.selectedDetail?.extension?.upgrade?.let { up ->
                                        up.renameTo == remoteExtId || up.marketId == remoteExtId
                                    } == true
                            }
                        } else {
                            null
                        }
                        remoteReloadDetails = listOfNotNull(remoteExtId, renamedSelectedId)
                            .distinct()
                            .map { id -> Triple(hubGen, id, resolvedRemoteOwner) }
                    }
                    if (shouldRefreshRemoteCatalog) {
                        remoteRefreshCatalogHubGen = hubGen
                    }
                }
                return@synchronized
            }
            val opOwner = SpatialAssistantGovernanceModel.normalizeManager(
                m.activeOperationOwner ?: activeOp!!.manager ?: m.previewTargetOwner,
            )
            val resolvedOwner = eventOwner ?: opOwner
            val stampedOp = if (operation.manager.isNullOrBlank() && resolvedOwner != null) {
                operation.copy(manager = resolvedOwner)
            } else {
                operation
            }
            when (operation.state) {
                ExtensionOperation.Succeeded -> {
                    previewOpJob?.cancel(); previewOpJob = null; previewOpSeq++
                    previewOpRequireLegacy = false
                    retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
                    completionHubGen = hubGen
                    val isUpgrade = stampedOp.kind == "upgrade" ||
                        (!m.previewUpgradeOf.isNullOrBlank() && (stampedOp.extension.isBlank() || m.previewUpgradeOf == stampedOp.extension))
                    completionAction = completeOperationSucceededLocked(
                        op = stampedOp,
                        hubGen = hubGen,
                        fallbackOwner = resolvedOwner,
                        isUpgrade = isUpgrade,
                    )
                }
                ExtensionOperation.Canceled -> {
                    previewOpJob?.cancel(); previewOpJob = null; previewOpSeq++
                    previewOpRequireLegacy = false
                    activeOperationIsLegacy = false
                    clearObservedConsentPreviewIdLocked()
                    retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                previewing = false,
                                committingPreview = false,
                                cancelingOperation = false,
                                activePreview = null,
                                previewConsentToken = 0L,
                                previewLegacyAllowed = false,
                                activeOperation = null,
                                activeOperationOwner = null,
                                previewTargetMarket = null,
                                previewTargetId = null,
                                previewUpgradeOf = null,
                                previewTargetOwner = null,
                                feedback = SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.OperationCanceled),
                            ),
                        )
                    }
                }
                ExtensionOperation.Failed -> {
                    // R43-P2-2 / R45-P2-4 / R46-P2-6: Go withdraws old failed op F's retryability and pushes F as
                    // `Failed` BEFORE returning the newly created retry op N (`extension_operations_routes.go:104-116`).
                    // Never cancel our in-flight retry handoff on F's `Failed` push, while preserving `stampedOp` so
                    // a competing retry's `409 not_retryable` failure can disable Retry on F cleanly!
                    if (retryingSourceOpId == operation.id && retryingSourceOpSeq == previewOpSeq &&
                        (previewOpJob == null || previewOpJob?.isActive == true)
                    ) {
                        retryingSourceSupersededOp = stampedOp
                        return SpatialMarketOperationEventResult()
                    }
                    val failedWasLegacy = !isDemoLocked() &&
                        resolvedOwner == null &&
                        m.previewTargetOwner == null &&
                        (previewOpRequireLegacy || activeOperationIsLegacy || m.previewLegacyAllowed || m.catalogLegacyAllowed || !hasMultiManagerSignalsLocked())
                    previewOpJob?.cancel(); previewOpJob = null; previewOpSeq++
                    previewOpRequireLegacy = false
                    activeOperationIsLegacy = failedWasLegacy
                    clearObservedConsentPreviewIdLocked()
                    retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                previewing = false,
                                committingPreview = false,
                                cancelingOperation = false,
                                activePreview = null,
                                previewConsentToken = 0L,
                                previewLegacyAllowed = false,
                                activeOperation = stampedOp,
                                activeOperationOwner = resolvedOwner,
                                feedback = SpatialMarketFeedback(
                                    detail = operation.error?.let { ShareRedact.stripHubCredentialsInText(it) },
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
                ExtensionOperation.Running -> {
                    // R44-P2-2 / R45-P2-6 / R45-P2-7 / R46-P2-4 / R46-P2-5:
                    // - If an explicit Cancel DELETE is currently in flight for an ALREADY-Running operation (no
                    //   NeedsConsent -> Running consent transition!), an ordinary download-progress Running push MUST
                    //   NOT cancel the DELETE job or clear `cancelingOperation`!
                    // - Otherwise, supersede any active poll / NeedsConsent recovery / NeedsConsent-stage cancel,
                    //   preserve legacy provenance (`preserveLegacyOp`) so a Running takeover never drops legacy
                    //   origin, and launch fresh polling from `stampedOp`!
                    val cancelInFlightOnRunning = m.cancelingOperation &&
                        activeOp?.state == ExtensionOperation.Running &&
                        m.activePreview == null
                    val supersedeInFlightPoll = !cancelInFlightOnRunning && (
                        m.previewing ||
                            m.cancelingOperation ||
                            activeOp?.state == ExtensionOperation.NeedsConsent ||
                            m.activePreview != null ||
                            previewOpJob?.isActive == true
                        )
                    if (supersedeInFlightPoll) {
                        val preserveLegacyOp = !isDemoLocked() &&
                            resolvedOwner == null &&
                            m.previewTargetOwner == null &&
                            (previewOpRequireLegacy || m.previewLegacyAllowed || m.catalogLegacyAllowed || !hasMultiManagerSignalsLocked())
                        previewOpJob?.cancel(); previewOpJob = null
                        previewOpRequireLegacy = preserveLegacyOp
                        clearObservedConsentPreviewIdLocked()
                        retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
                        val pollSeq = ++previewOpSeq
                        val api = if (isDemoLocked()) null else activeApiLocked(hubGen)
                        if (api != null) {
                            resumeRunningPoll = Triple(stampedOp, resolvedOwner, pollSeq)
                            resumeRunningLegacyOrigin = preserveLegacyOp
                            resumeRunningApi = api
                            resumeRunningConn = activeLiveConnectionLocked()
                            resumeRunningScope = activeScopeLocked() ?: defaultScope
                            completionHubGen = hubGen
                        }
                    }
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                previewing = if (supersedeInFlightPoll) false else current.extensionMarkets.previewing,
                                committingPreview = if (supersedeInFlightPoll) false else current.extensionMarkets.committingPreview,
                                cancelingOperation = if (supersedeInFlightPoll) false else current.extensionMarkets.cancelingOperation,
                                activeOperation = stampedOp,
                                activeOperationOwner = resolvedOwner,
                                activePreview = null,
                                previewConsentToken = 0L,
                                previewLegacyAllowed = false,
                            ),
                        )
                    }
                }
                ExtensionOperation.NeedsConsent -> {
                    // R47-P2-4: Go accepts cancellation during BOTH pre-consent Running AND NeedsConsent
                    // (`extension_operations_routes.go:138-153`). If an explicit Cancel DELETE is already in flight,
                    // NEVER cancel `previewOpJob` or clear `cancelingOperation` when a Running->NeedsConsent push
                    // arrives; keep the DELETE running and only update `activeOperation` metadata!
                    if (m.cancelingOperation) {
                        val (consistentCancelPreview, cancelAuthPreviewId) = sanitizeNeedsConsentPreview(stampedOp)
                        val sanitizedCancelOp = if (consistentCancelPreview == null && stampedOp.preview != null) {
                            stampedOp.copy(preview = null)
                        } else {
                            stampedOp
                        }
                        if (cancelAuthPreviewId != null) {
                            recordObservedConsentPreviewIdLocked(sanitizedCancelOp.id, cancelAuthPreviewId)
                        }
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    activeOperation = sanitizedCancelOp,
                                    activeOperationOwner = resolvedOwner,
                                    activePreview = null,
                                    previewConsentToken = 0L,
                                    previewLegacyAllowed = false,
                                ),
                            )
                        }
                    } else {
                    // R60-P1-3 / R61-P2-1: Reject inconsistent nested previews where operation-level `previewId`
                    // disagrees with `preview.previewId`, record the authoritative observed consent previewId, and
                    // NEVER retain an obsolete `activePreview` across disagreeing OR subsequent ID-less pushes!
                    val (consistentIncomingPreview, incomingAuthPreviewId) = sanitizeNeedsConsentPreview(stampedOp)
                    val sanitizedOp = if (consistentIncomingPreview == null && stampedOp.preview != null) {
                        stampedOp.copy(preview = null)
                    } else {
                        stampedOp
                    }
                    if (incomingAuthPreviewId != null) {
                        recordObservedConsentPreviewIdLocked(sanitizedOp.id, incomingAuthPreviewId)
                    }
                    val requiredPreviewId = incomingAuthPreviewId
                        ?: latestObservedConsentPreviewId?.takeIf { it.first == sanitizedOp.id }?.second
                    val retainedPreview = m.activePreview?.takeIf { cur ->
                        val curId = cur.previewId.trim()
                        requiredPreviewId == null || (curId.isNotEmpty() && curId == requiredPreviewId)
                    }
                    val existingPreview = consistentIncomingPreview?.takeIf { p ->
                        val pid = p.previewId.trim()
                        requiredPreviewId == null || (pid.isNotEmpty() && pid == requiredPreviewId)
                    } ?: retainedPreview
                    if (existingPreview != null) {
                        val wasLegacyConsent = !isDemoLocked() &&
                            resolvedOwner == null &&
                            m.previewTargetOwner == null &&
                            (previewOpRequireLegacy || m.previewLegacyAllowed || m.catalogLegacyAllowed || !hasMultiManagerSignalsLocked())
                        previewOpJob?.cancel(); previewOpJob = null; previewOpSeq++
                        previewOpRequireLegacy = false
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    previewing = false,
                                    committingPreview = false,
                                    cancelingOperation = false,
                                    activeOperation = sanitizedOp,
                                    activeOperationOwner = resolvedOwner,
                                    activePreview = existingPreview,
                                    previewConsentToken = nextPreviewConsentTokenLocked(current.extensionMarkets, existingPreview),
                                    previewLegacyAllowed = wasLegacyConsent,
                                ),
                            )
                        }
                    } else {
                        // R43-P2-3 / R45-P2-2 / R60-P1-3 / R61-P2-1: Pushed `NeedsConsent` events omitting the preview
                        // payload OR carrying an inconsistent/changed `previewId` invalidate any previous preview/token
                        // and trigger a pinned individual-operation GET validated against `requiredPreviewId`!
                        val api = if (isDemoLocked()) null else activeApiLocked(hubGen)
                        if (api != null) {
                            val isLegacyRecovery = !isDemoLocked() &&
                                resolvedOwner == null &&
                                m.previewTargetOwner == null &&
                                (m.previewLegacyAllowed || m.catalogLegacyAllowed || !hasMultiManagerSignalsLocked())
                            previewOpJob?.cancel()
                            previewOpRequireLegacy = isLegacyRecovery
                            val fetchSeq = ++previewOpSeq
                            needsConsentFetch = Triple(sanitizedOp, resolvedOwner, fetchSeq)
                            needsConsentExpectedPreviewId = requiredPreviewId
                            needsConsentApi = api
                            needsConsentConn = activeLiveConnectionLocked()
                            needsConsentScope = activeScopeLocked() ?: defaultScope
                            completionHubGen = hubGen
                            state.update { current ->
                                current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        previewing = true,
                                        committingPreview = false,
                                        cancelingOperation = false,
                                        activeOperation = sanitizedOp,
                                        activeOperationOwner = resolvedOwner,
                                        activePreview = null,
                                        previewConsentToken = 0L,
                                        previewLegacyAllowed = isLegacyRecovery,
                                    ),
                                )
                            }
                        } else {
                            state.update { current ->
                                current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        previewing = false,
                                        committingPreview = false,
                                        cancelingOperation = false,
                                        activeOperation = sanitizedOp,
                                        activeOperationOwner = resolvedOwner,
                                        activePreview = null,
                                        previewConsentToken = 0L,
                                        previewLegacyAllowed = false,
                                    ),
                                )
                            }
                        }
                    }
                    }
                }
            }
        }
        if (ambiguousUninstallVerifyReqs.isNotEmpty()) {
            val verifyApi = ambiguousUninstallVerifyApi
            val verifyScope = ambiguousUninstallVerifyScope
            val verifyConn = ambiguousUninstallVerifyConn
            val verifyHubGen = ambiguousUninstallVerifyHubGen
            val hadDetailSet = ambiguousUninstallVerifyHadDetail
            val verifyDedupKey = ambiguousUninstallVerifyDedupKey
            if (verifyApi != null && verifyScope != null) {
                val verifyJob = verifyScope.launchTracked(Dispatchers.IO) {
                    for ((candidateId, candidateOwner, verifyStartSeq) in ambiguousUninstallVerifyReqs) {
                        val res = runCatching {
                            withContext(requestManagerContext(candidateOwner)) {
                                verifyApi.extension(candidateId)
                            }
                        }
                        val err = res.exceptionOrNull()
                        if (err is CancellationException) throw err
                        val notFound = (err as? HubFailure)?.let { hf ->
                            (hf.status == 404 || hf.status == 410) && !isNoManagerError(hf)
                        } == true
                        var shouldRefreshAfterVerifyEvict = false
                        var evictedByVerify = false
                        var needsReconcileAfterTransient = false
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() != verifyHubGen || activeLiveConnectionLocked() !== verifyConn || isDemoLocked()) {
                                return@launchTracked
                            }
                            if (res.isSuccess) {
                                val detail = res.getOrNull()
                                val presentOwner = SpatialAssistantGovernanceModel.normalizeManager(detail?.extension?.manager) ?: candidateOwner
                                val presentCanonical = detail?.extension?.id?.trim()?.ifBlank { candidateId } ?: candidateId
                                recordPositiveExtensionObservationLocked(verifyHubGen, presentOwner, presentCanonical, explicitSeq = verifyStartSeq)
                                if (presentCanonical != candidateId) {
                                    recordPositiveExtensionObservationLocked(verifyHubGen, presentOwner, candidateId, explicitSeq = verifyStartSeq)
                                }
                            } else if (notFound) {
                                val supersededSinceVerify = hasNewerPositiveObservationLocked(candidateOwner, candidateId, verifyStartSeq) ||
                                    (candidateId !in hadDetailSet && isMatchingDetailLoadedLocked(candidateOwner, candidateId))
                                val verifiedPromptSeq = ambiguousUninstallVerifyPromptSeq
                                val alreadyNotifiedForSeq = wasRemovedIdAlreadyNotifiedForSeqLocked(verifiedPromptSeq, candidateId)
                                if (!supersededSinceVerify && !alreadyNotifiedForSeq) {
                                    evictedByVerify = true
                                    val curDefault = resolveConcreteDefaultOwnerLocked(verifyHubGen, isDemo = false)
                                    val mNow = state.value.extensionMarkets
                                    val catOwnerNorm = SpatialAssistantGovernanceModel.normalizeManager(mNow.catalogOwner)
                                    val catInFlight = mNow.catalogLoading || catalogJob?.isActive == true
                                    val affectsCat = candidateOwner == null || catOwnerNorm == null || catOwnerNorm == candidateOwner || catInFlight
                                    val hadCat = mNow.catalog != null || catInFlight
                                    if (affectsCat && hadCat) {
                                        catalogJob?.cancel(); catalogJob = null; catalogRequireLegacy = false; catalogSeq++
                                    }
                                    shouldRefreshAfterVerifyEvict = affectsCat && (hadCat || mNow.activeTab == SpatialExtensionsTab.Market)
                                    recordNotifiedRemovedIdLocked(verifiedPromptSeq, candidateId)
                                    notifyExtensionUninstalled(verifyHubGen, candidateId, candidateOwner)
                                    onExtensionRowMutatedLocked(verifyHubGen)
                                    val removeSet = setOf(candidateId)
                                    // R65-P2-2 / R65-P2-3 / R69-P2-1: Require exact `uninstallSeq == verifiedPromptSeq`
                                    // AND verify the prompt target (including any rename destinations!) was NOT
                                    // superseded or definitively rejected/completed before attributing warnings or
                                    // Uninstalled feedback!
                                    val matchesSameUninstallSeq = verifiedPromptSeq > 0L && uninstallSeq == verifiedPromptSeq
                                    val verifyPromptSuperseded = verifiedPromptSeq > 0L && (
                                        verifiedPromptSeq in supersededUninstallSeqs ||
                                            verifiedPromptSeq in definitiveRejectedUninstallSeqs ||
                                            (ambiguousUninstallVerifyPrompt != null && wasUninstallPromptSupersededSinceLocked(
                                                prompt = ambiguousUninstallVerifyPrompt,
                                                dispatchTargetOwner = candidateOwner,
                                                sinceEpoch = ambiguousUninstallVerifyStartEpoch,
                                                currentDefaultOwner = curDefault,
                                                includePackMemberDrift = false,
                                            ))
                                        )
                                    val verifiedPromptStillInFlight = matchesSameUninstallSeq && mNow.uninstalling
                                    if (verifiedPromptStillInFlight) {
                                        // R71-P2-1: Always record already-evicted IDs for this in-flight sequence so
                                        // a subsequent HTTP 200 + presence probe 404 never emits duplicate uninstall
                                        // notifications, while gating WS warning attribution strictly on `!verifyPromptSuperseded`!
                                        wsObservedUninstallRemovedIdsBySeq[verifiedPromptSeq] =
                                            wsObservedUninstallRemovedIdsBySeq[verifiedPromptSeq].orEmpty() + removeSet
                                        if (!verifyPromptSuperseded) {
                                            wsObservedUninstallSeqs.add(verifiedPromptSeq)
                                            if (ambiguousUninstallVerifyWarnings.isNotEmpty()) {
                                                wsObservedUninstallWarningsBySeq[verifiedPromptSeq] = ambiguousUninstallVerifyWarnings
                                            }
                                        }
                                    }
                                    val matchedEndedPrompt = matchesSameUninstallSeq &&
                                        !verifiedPromptStillInFlight &&
                                        mNow.uninstallPrompt?.promptToken == ambiguousUninstallVerifyPromptToken
                                    val matchedUnverifiedEnded = matchesSameUninstallSeq &&
                                        !verifiedPromptStillInFlight &&
                                        unverifiedEndedUninstallSeqs.remove(verifiedPromptSeq)
                                    val publishVerifiedOutcome = (matchedEndedPrompt || matchedUnverifiedEnded) &&
                                        !verifyPromptSuperseded
                                    val sameAttemptFailureFeedback = publishVerifiedOutcome &&
                                        uninstallFailureFeedbackOwner?.let { (ownerSeq, ownerFb) ->
                                            ownerSeq == verifiedPromptSeq && mNow.feedback === ownerFb
                                        } == true
                                    if (sameAttemptFailureFeedback) {
                                        uninstallFailureFeedbackOwner = null
                                    }
                                    state.update { cur ->
                                        val isSameAttemptFeedback = sameAttemptFailureFeedback && cur.extensionMarkets.feedback === mNow.feedback
                                        cur.copy(
                                            hubParity = cur.hubParity.copy(
                                                extensions = filterRemovedExtensionsForOwner(
                                                    extensions = cur.hubParity.extensions,
                                                    removedIds = removeSet,
                                                    targetOwner = candidateOwner,
                                                    currentDefaultOwner = curDefault,
                                                ),
                                            ),
                                            extensions = cur.extensions.copy(
                                                renamedAliases = pruneRenamedAliasesForRemoved(cur.extensions.renamedAliases, removeSet, candidateOwner),
                                            ),
                                            extensionMarkets = cur.extensionMarkets.copy(
                                                catalog = if (affectsCat) null else cur.extensionMarkets.catalog,
                                                catalogLoading = if (shouldRefreshAfterVerifyEvict) true else cur.extensionMarkets.catalogLoading,
                                                uninstallPrompt = if (matchedEndedPrompt && cur.extensionMarkets.uninstallPrompt?.promptToken == ambiguousUninstallVerifyPromptToken) {
                                                    null
                                                } else {
                                                    cur.extensionMarkets.uninstallPrompt
                                                },
                                                removalWarnings = if (publishVerifiedOutcome && ambiguousUninstallVerifyWarnings.isNotEmpty()) {
                                                    SpatialRemovalWarningsNotice(ambiguousUninstallVerifyExtName, ambiguousUninstallVerifyWarnings)
                                                } else {
                                                    cur.extensionMarkets.removalWarnings
                                                },
                                                feedback = when {
                                                    publishVerifiedOutcome && ambiguousUninstallVerifyWarnings.isEmpty() && (
                                                        cur.extensionMarkets.feedback == null ||
                                                            isSameAttemptFeedback ||
                                                            cur.extensionMarkets.feedback.noticeKind == SpatialMarketNoticeKind.TargetExtensionNotInstalled
                                                        ) -> SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.Uninstalled)
                                                    publishVerifiedOutcome && (
                                                        isSameAttemptFeedback ||
                                                            (matchedUnverifiedEnded && cur.extensionMarkets.feedback?.noticeKind == SpatialMarketNoticeKind.TargetExtensionNotInstalled)
                                                        ) -> null
                                                    else -> cur.extensionMarkets.feedback
                                                },
                                            ),
                                        )
                                    }
                                }
                            } else {
                                needsReconcileAfterTransient = true
                            }
                        }
                        if (evictedByVerify) {
                            onExtensionsChanged(verifyHubGen)
                            if (shouldRefreshAfterVerifyEvict) {
                                refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = verifyHubGen)
                            }
                        } else if (needsReconcileAfterTransient) {
                            onExtensionsChanged(verifyHubGen)
                        }
                    }
                }
                if (verifyDedupKey != null) {
                    verifyJob.invokeOnCompletion {
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == verifyHubGen) {
                                inFlightAmbiguousVerifyOpIds.remove(verifyDedupKey)
                                putBoundedLocked(handledRemoteUninstallOpIds, verifyDedupKey, Unit, maxSize = 64)
                            }
                        }
                    }
                }
            } else {
                onExtensionsChanged(verifyHubGen)
            }
        }
        remoteReloadDetails.forEach { (hubGen, extId, owner) ->
            onExtensionDetailNeedsReload?.invoke(hubGen, extId, owner)
        }
        remoteRefreshCatalogHubGen?.let { hubGen ->
            refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
        }
        completionAction?.let { action ->
            finishOperationSucceededPostLock(completionHubGen, action)
        }
        val runningReq = resumeRunningPoll
        val runningApi = resumeRunningApi
        val runningScope = resumeRunningScope
        if (runningReq != null && runningApi != null && runningScope != null) {
            val (runningOp, runningOwner, pollSeq) = runningReq
            val conn = resumeRunningConn
            val hubGen = completionHubGen
            val job = runningScope.launchTracked(Dispatchers.IO) {
                var reloadAfterConcreteCancel = false
                try {
                    pollOperationUntilStop(
                        api = runningApi,
                        initial = runningOp,
                        hubGen = hubGen,
                        connection = conn,
                        seq = pollSeq,
                        isUpgrade = runningOp.kind == "upgrade",
                        targetOwner = runningOwner,
                        legacyOrigin = resumeRunningLegacyOrigin,
                    )
                } finally {
                    synchronized(hubStorageLock) {
                        if (previewOpCanceledByConcreteSeq == pollSeq) {
                            previewOpCanceledByConcreteSeq = 0L
                            reloadAfterConcreteCancel = currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn
                        }
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && previewOpSeq == pollSeq) {
                            previewOpJob = null
                            previewOpRequireLegacy = false
                            val curM = state.value.extensionMarkets
                            if (curM.previewing || curM.committingPreview) {
                                state.update {
                                    it.copy(
                                        extensionMarkets = it.extensionMarkets.copy(
                                            previewing = false,
                                            committingPreview = false,
                                        ),
                                    )
                                }
                            }
                        }
                    }
                    if (reloadAfterConcreteCancel) {
                        refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                    }
                }
            }
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && previewOpSeq == pollSeq) {
                    if (job.isActive) previewOpJob = job
                } else {
                    job.cancel()
                }
            }
        }
        val consentReq = needsConsentFetch
        val consentApi = needsConsentApi
        val consentScope = needsConsentScope
        if (consentReq != null && consentApi != null && consentScope != null) {
            val (consentOp, consentOwner, fetchSeq) = consentReq
            val conn = needsConsentConn
            val hubGen = completionHubGen
            val job = consentScope.launchTracked(Dispatchers.IO) {
                var reloadAfterConcreteCancel = false
                try {
                    val legacyRecovery = synchronized(hubStorageLock) {
                        currentGenLocked() == hubGen && previewOpSeq == fetchSeq && previewOpRequireLegacy
                    }
                    pollOperationUntilStop(
                        api = consentApi,
                        initial = consentOp,
                        hubGen = hubGen,
                        connection = conn,
                        seq = fetchSeq,
                        isUpgrade = consentOp.kind == "upgrade",
                        targetOwner = consentOwner,
                        legacyOrigin = legacyRecovery,
                        expectedPreviewId = needsConsentExpectedPreviewId,
                    )
                } finally {
                    synchronized(hubStorageLock) {
                        if (previewOpCanceledByConcreteSeq == fetchSeq) {
                            previewOpCanceledByConcreteSeq = 0L
                            reloadAfterConcreteCancel = currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn
                        }
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && previewOpSeq == fetchSeq) {
                            previewOpJob = null
                            previewOpRequireLegacy = false
                            if (state.value.extensionMarkets.previewing) {
                                state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(previewing = false)) }
                            }
                        }
                    }
                    if (reloadAfterConcreteCancel) {
                        refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                    }
                }
            }
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === conn && previewOpSeq == fetchSeq) {
                    if (job.isActive) previewOpJob = job
                } else {
                    job.cancel()
                }
            }
        }
        return SpatialMarketOperationEventResult(uninstallEvictionSuperseded = uninstallEvictionSuperseded)
    }

    /**
     * R39-P1-3 / R40-P1-1 / R40-P2-2: Invalidate cached Market catalog & stale catalog uninstall prompts whenever
     * default-manager ownership changes or the socket reconnects, ALWAYS clearing `catalogLoading` (and re-triggering
     * an active Market tab load so a `ManagersEvent` mid-load can never strand the first catalog load!).
     */
    fun onManagersRosterInvalidated(expectedHubGen: Long) {
        var shouldReloadMarketCatalog = false
        var resumeStrandedOp: Triple<ExtensionOperation, String, Long>? = null
        var resumeStrandedExpectedPreviewId: String? = null
        var resumeStrandedApi: ExtensionManagement? = null
        var resumeStrandedConn: OkHttpHubConnection? = null
        var resumeStrandedScope: CoroutineScope? = null
        synchronized(hubStorageLock) {
            if (currentGenLocked() != expectedHubGen) return
            if (defaultManagerDiscovery != null && !defaultManagerDiscovery.isOwnershipInvalidatedLocked(expectedHubGen)) {
                defaultManagerDiscovery.invalidateOwnershipLocked(expectedHubGen)
            }
            val curM = state.value.extensionMarkets
            val wasLoading = curM.catalogLoading
            val hadCatalog = curM.catalog != null
            val onMarketTab = curM.activeTab == SpatialExtensionsTab.Market
            // R40-P2-2 / R41-P2-1: Reload Market catalog on roster invalidation whether the user was still
            // loading OR viewing a settled Market catalog, so routine ManagersEvent notifications (e.g. inbox count)
            // never leave the Market tab blank!
            shouldReloadMarketCatalog = (wasLoading || hadCatalog) && onMarketTab && !isDemoLocked()
            catalogJob?.cancel(); catalogJob = null; catalogRequireLegacy = false; catalogSeq++
            // R41-P1-1: Cancel any in-flight unpinned registry mutation so owner discovery cannot redirect it to B!
            marketActionJob?.cancel(); marketActionJob = null; marketActionRequireLegacy = false; marketActionSeq++
            // R48-P2-2 / R49-P2-3: Whenever roster invalidation discards an ownerless legacy operation/preview/poll,
            // ALSO cancel `previewOpJob` and advance `previewOpSeq` (and only consult `activeOperationIsLegacy` when
            // an activeOperation actually exists so a dismissed legacy op can NEVER cancel a later concrete preview!).
            val cancelLegacyPreviewOp = !isDemoLocked() && (
                previewOpRequireLegacy ||
                    (activeOperationIsLegacy && curM.activeOperation != null) ||
                    (curM.activeOperation != null &&
                        curM.activeOperationOwner == null &&
                        curM.activeOperation.manager.isNullOrBlank() &&
                        curM.previewTargetOwner == null)
                )
            if (cancelLegacyPreviewOp) {
                previewOpJob?.cancel(); previewOpJob = null
                previewOpRequireLegacy = false
                activeOperationIsLegacy = false
                retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
                previewOpSeq++
            }
            // R49-P1-1: Also cancel any in-flight unpinned legacy uninstall whose `/managers` discovery was running
            // across reconnect / roster invalidation so superseded legacy evidence can NEVER dispatch a DELETE!
            val cancelLegacyUninstall = !isDemoLocked() && uninstallRequireLegacy && (uninstallJob?.isActive == true || curM.uninstalling)
            if (cancelLegacyUninstall) {
                uninstallJob?.cancel(); uninstallJob = null
                uninstallRequireLegacy = false
                uninstallSeq++
            }
            state.update { current ->
                val m = current.extensionMarkets
                val clearPrompt = cancelLegacyUninstall ||
                    ((m.uninstallPrompt?.fromMarketCatalog == true || m.uninstallPrompt?.legacyOwnerAllowed == true) && !m.uninstalling)
                // R44-P1-3 / R47-P2-2 / R48-P2-2: Discard obsolete ownerless legacy previews AND operations on
                // roster invalidation so neither can survive, resurface from an old poll, or block a new manager!
                val clearLegacyPreview = cancelLegacyPreviewOp || (
                    m.activePreview != null &&
                        m.previewTargetOwner == null &&
                        m.activeOperationOwner == null &&
                        m.previewLegacyAllowed &&
                        !m.committingPreview
                    )
                val dropLegacyActiveOp = cancelLegacyPreviewOp && (
                    m.activeOperation == null ||
                        (m.activeOperationOwner == null && m.activeOperation.manager.isNullOrBlank())
                    )
                val clearLegacyMeta = (clearLegacyPreview && m.activeOperation == null) || dropLegacyActiveOp
                current.copy(
                    extensionMarkets = m.copy(
                        catalog = null,
                        catalogOwner = null,
                        catalogLegacyAllowed = false,
                        catalogLoading = shouldReloadMarketCatalog,
                        marketActionBusy = false,
                        marketOwnerEpoch = m.marketOwnerEpoch + 1L,
                        previewing = if (cancelLegacyPreviewOp) false else m.previewing,
                        committingPreview = if (cancelLegacyPreviewOp) false else m.committingPreview,
                        cancelingOperation = if (cancelLegacyPreviewOp) false else m.cancelingOperation,
                        activePreview = if (clearLegacyPreview || dropLegacyActiveOp) null else m.activePreview,
                        previewConsentToken = if (clearLegacyPreview || dropLegacyActiveOp) 0L else m.previewConsentToken,
                        previewLegacyAllowed = if (clearLegacyPreview || dropLegacyActiveOp) false else m.previewLegacyAllowed,
                        activeOperation = if (dropLegacyActiveOp) null else m.activeOperation,
                        activeOperationOwner = if (dropLegacyActiveOp) null else m.activeOperationOwner,
                        previewTargetMarket = if (clearLegacyMeta) null else m.previewTargetMarket,
                        previewTargetId = if (clearLegacyMeta) null else m.previewTargetId,
                        previewUpgradeOf = if (clearLegacyMeta) null else m.previewUpgradeOf,
                        previewTargetOwner = if (clearLegacyMeta) null else m.previewTargetOwner,
                        uninstalling = if (cancelLegacyUninstall) false else m.uninstalling,
                        uninstallPrompt = if (clearPrompt) null else m.uninstallPrompt,
                    ),
                )
            }
            // R48-P2-3 / R49-P2-2 / R50-P2-7: Replace any pre-reconnect poll (including post-consent `Running` polls
            // where `committingPreview` is still true once `POST /agree` returned!) or resume a stopped poll for a
            // surviving concrete-owner live operation so reconnect ALWAYS reconciles completion or 404 expiry!
            val mAfter = state.value.extensionMarkets
            val strandedOp = mAfter.activeOperation?.takeIf { it.active }
            if (!isDemoLocked() &&
                strandedOp != null &&
                !mAfter.cancelingOperation &&
                agreeOrRetryPostInFlightSeq != previewOpSeq
            ) {
                val opOwner = SpatialAssistantGovernanceModel.normalizeManager(
                    mAfter.activeOperationOwner ?: strandedOp.manager ?: mAfter.previewTargetOwner,
                )
                val api = activeApiLocked(expectedHubGen)
                if (opOwner != null && api != null) {
                    previewOpJob?.cancel(); previewOpJob = null
                    val pollSeq = ++previewOpSeq
                    resumeStrandedOp = Triple(strandedOp, opOwner, pollSeq)
                    resumeStrandedExpectedPreviewId = latestObservedConsentPreviewId?.takeIf { it.first == strandedOp.id }?.second
                    resumeStrandedApi = api
                    resumeStrandedConn = activeLiveConnectionLocked()
                    resumeStrandedScope = activeScopeLocked() ?: defaultScope
                }
            }
        }
        val strandedReq = resumeStrandedOp
        val strandedApi = resumeStrandedApi
        val strandedScope = resumeStrandedScope
        if (strandedReq != null && strandedApi != null && strandedScope != null) {
            val (strandedOp, opOwner, pollSeq) = strandedReq
            val conn = resumeStrandedConn
            val job = strandedScope.launchTracked(Dispatchers.IO) {
                try {
                    pollOperationUntilStop(
                        api = strandedApi,
                        initial = strandedOp,
                        hubGen = expectedHubGen,
                        connection = conn,
                        seq = pollSeq,
                        isUpgrade = strandedOp.kind == "upgrade",
                        targetOwner = opOwner,
                        forceFreshPollFirst = true,
                        expectedPreviewId = resumeStrandedExpectedPreviewId,
                    )
                } finally {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == expectedHubGen && activeLiveConnectionLocked() === conn && previewOpSeq == pollSeq) {
                            previewOpJob = null
                            val curM = state.value.extensionMarkets
                            if (curM.previewing || curM.committingPreview) {
                                state.update {
                                    it.copy(
                                        extensionMarkets = it.extensionMarkets.copy(
                                            previewing = false,
                                            committingPreview = false,
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            }
            synchronized(hubStorageLock) {
                if (currentGenLocked() == expectedHubGen && activeLiveConnectionLocked() === conn && previewOpSeq == pollSeq) {
                    if (job.isActive) previewOpJob = job
                } else {
                    job.cancel()
                }
            }
        }
        if (shouldReloadMarketCatalog) {
            refreshCatalog(forceRefresh = false, expectedHubGen = expectedHubGen)
        }
    }

    /**
     * R39-P1-2: Dismisses any non-uninstalling uninstall confirmation prompt that does not belong to the newly
     * focused `(extensionId, owner)` detail pane so navigating from A/X to B/X never leaves A's prompt live!
     */
    fun dismissMismatchedUninstallPrompt(
        extensionId: String?,
        owner: String?,
        expectedHubGen: Long? = null,
    ) {
        val normTargetId = extensionId?.trim()?.takeIf(String::isNotEmpty)
        val normTargetOwner = SpatialAssistantGovernanceModel.normalizeManager(owner)
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            val m = state.value.extensionMarkets
            if (m.uninstalling) return
            val prompt = m.uninstallPrompt ?: return
            val promptOwner = SpatialAssistantGovernanceModel.normalizeManager(prompt.targetOwner)
            val matches = normTargetId != null &&
                prompt.extensionId == normTargetId &&
                (promptOwner == normTargetOwner || (prompt.legacyOwnerAllowed && normTargetOwner == null))
            if (!matches) {
                uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null; uninstallPackProbeSeq++
                state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(uninstallPrompt = null)) }
            }
        }
    }

    // ---- Tab, Registry & Feedback Controls ----

    fun selectTab(tab: SpatialExtensionsTab, expectedHubGen: Long? = null) {
        val shouldLoadCatalog: Boolean
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val isDemo = isDemoLocked()
            val m = state.value.extensionMarkets
            val currentDefault = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = isDemo)
            // R39-P1-3 / R40-P1-1: Refresh Market catalog whenever absent OR its cached catalogOwner no longer
            // matches the live default (including when default ownership is currently invalidated/unknown!).
            val catalogStale = !isDemo && m.catalog != null && (
                (m.catalogOwner != null && m.catalogOwner != currentDefault) ||
                    (m.catalogOwner == null && currentDefault != null)
                )
            shouldLoadCatalog = tab == SpatialExtensionsTab.Market && (m.catalog == null || catalogStale)
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        activeTab = tab,
                        catalog = if (catalogStale) null else it.extensionMarkets.catalog,
                        catalogOwner = if (catalogStale) null else it.extensionMarkets.catalogOwner,
                    ),
                )
            }
        }
        if (shouldLoadCatalog) {
            refreshCatalog(forceRefresh = false, expectedHubGen = expectedHubGen)
        }
    }

    fun setMarketsRegistryOpen(open: Boolean, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(marketsRegistryOpen = open)) }
        }
    }

    fun dismissFeedback(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(feedback = null)) }
        }
    }

    fun dismissPartialUninstall(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(partialUninstall = null)) }
        }
    }

    fun dismissRemovalWarnings(expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(removalWarnings = null)) }
        }
    }

    // ---- Catalog Search, Filtering & Refresh ----

    fun updateCatalogQuery(query: String, expectedHubGen: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(searchQuery = query)) }
        }
        refreshCatalog(forceRefresh = false, debounce = true, expectedHubGen = expectedHubGen)
    }

    fun selectCatalogMarket(marketId: String?, expectedHubGen: Long? = null) {
        val normalized = marketId?.trim()?.takeIf(String::isNotEmpty)
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(selectedMarketId = normalized)) }
        }
        refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = expectedHubGen)
    }

    fun refreshCatalog(
        forceRefresh: Boolean = false,
        debounce: Boolean = false,
        expectedHubGen: Long? = null,
    ) {
        val hubGen: Long
        val seq: Long
        val query: String
        val marketId: String?
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            query = state.value.extensionMarkets.searchQuery.trim()
            marketId = state.value.extensionMarkets.selectedMarketId
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            catalogJob?.cancel()
            seq = ++catalogSeq
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        catalogLoading = true,
                        catalogError = null,
                    ),
                )
            }
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || catalogSeq != seq) return
                val catalog = buildDemoCatalogLocked(query, marketId)
                val keepMarket = marketId?.takeIf { id -> catalog.markets.any { it.id == id } }
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            catalog = catalog,
                            catalogLegacyAllowed = true,
                            selectedMarketId = keepMarket,
                            catalogLoading = false,
                            catalogError = null,
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && catalogSeq == seq) {
                    state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(catalogLoading = false)) }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO) {
            try {
                if (debounce && searchDebounceMs > 0L) {
                    delay(searchDebounceMs)
                }
                // R39-P1-3 / R39-P2-1 / R41-P1-1: Resolve & pin the concrete default manager serving this catalog so
                // cold starts establish ownership and non-legacy hubs NEVER publish an ownerless (`catalogOwner=null`)
                // catalog whose token/remove/uninstall actions could later rebind to another manager!
                val cachedDefaultOwner = synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || catalogSeq != seq) {
                        return@launchTracked
                    }
                    resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                }
                val resolvedCatalogOwner = if (cachedDefaultOwner != null) {
                    cachedDefaultOwner
                } else {
                    when (val outcome = fetchConcreteDefaultManagerOutcome(hubGen, connection)) {
                        is ManagerDiscoveryOutcome.Resolved -> outcome.owner
                        ManagerDiscoveryOutcome.LegacyUnsupported -> null
                        ManagerDiscoveryOutcome.Unresolved -> {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && catalogSeq == seq) {
                                    catalogJob = null
                                    state.update { current ->
                                        current.copy(
                                            extensionMarkets = current.extensionMarkets.copy(
                                                catalog = null,
                                                catalogOwner = null,
                                                catalogLoading = false,
                                                catalogError = null,
                                                feedback = current.extensionMarkets.feedback?.takeIf {
                                                    it.noticeKind == SpatialMarketNoticeKind.CatalogOwnerChanged
                                                } ?: SpatialMarketFeedback(
                                                    noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                                    isError = true,
                                                ),
                                            ),
                                        )
                                    }
                                }
                            }
                            return@launchTracked
                        }
                    }
                }
                if (resolvedCatalogOwner == null) {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || catalogSeq != seq) {
                            return@launchTracked
                        }
                        catalogRequireLegacy = true
                    }
                }
                val result = runCatching {
                    withContext(requestManagerContext(resolvedCatalogOwner)) {
                        api.catalog(query = query, market = marketId, refresh = forceRefresh)
                    }
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                var refetchWithoutDroppedMarket = false
                var refetchUnderConcreteOwner = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || catalogSeq != seq) return@launchTracked
                    catalogJob = null
                    catalogRequireLegacy = false
                    val liveDefaultOwner = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                    val legacySuperseded = resolvedCatalogOwner == null && (liveDefaultOwner != null || hasMultiManagerSignalsLocked())
                    // R46-P2-7 / R47-P2-5: Reject BOTH successful AND failed delayed concrete-owner catalog reads
                    // when shared discovery established a newer default manager B while A's GET was suspended!
                    val concreteDefaultDrifted = resolvedCatalogOwner != null && liveDefaultOwner != null && liveDefaultOwner != resolvedCatalogOwner
                    if (legacySuperseded || concreteDefaultDrifted) {
                        refetchUnderConcreteOwner = true
                        state.update { current ->
                            val prevM = current.extensionMarkets
                            current.copy(
                                extensionMarkets = prevM.copy(
                                    catalog = null,
                                    catalogOwner = null,
                                    catalogLegacyAllowed = false,
                                    marketOwnerEpoch = prevM.marketOwnerEpoch + 1L,
                                    catalogLoading = true,
                                    catalogError = null,
                                ),
                            )
                        }
                    } else {
                        result.onSuccess { catalog ->
                            // R42-P2-2: If the catalog was filtered by a market ID that does not exist on the serving
                            // manager (e.g. after switching A -> B), clear selectedMarketId and immediately refetch under
                            // All instead of publishing a filtered empty catalog under the All pill!
                            val requestedMarketMissing = marketId != null && catalog.markets.none { it.id == marketId }
                            if (requestedMarketMissing) {
                                refetchWithoutDroppedMarket = true
                                state.update { current ->
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            selectedMarketId = null,
                                            catalogLoading = true,
                                            catalogError = null,
                                        ),
                                    )
                                }
                            } else {
                                state.update { current ->
                                    val prevM = current.extensionMarkets
                                    val nextLegacy = resolvedCatalogOwner == null
                                    // R44-P1-4: Bump marketOwnerEpoch whenever ordinary refresh transitions (owner, legacyAllowed)
                                    // so stale legacy/manager row callbacks cannot silently rebind to the new manager!
                                    val ownerChanged = prevM.catalogOwner != resolvedCatalogOwner ||
                                        prevM.catalogLegacyAllowed != nextLegacy
                                    val keepMarket = prevM.selectedMarketId?.takeIf { id ->
                                        catalog.markets.any { it.id == id }
                                    }
                                    // R58-F1: Merge newly learned owner-scoped catalog `renameFrom` destinations onto
                                    // any open uninstall prompt so clearing the catalog later never erases rename evidence!
                                    val enrichedPrompt = prevM.uninstallPrompt?.let { curPrompt ->
                                        val promptOwner = SpatialAssistantGovernanceModel.normalizeManager(curPrompt.targetOwner)
                                        val currentDefaultForPrompt = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                                        val catalogBelongsToPrompt = when {
                                            promptOwner != null && resolvedCatalogOwner != null -> promptOwner == resolvedCatalogOwner
                                            promptOwner == null && resolvedCatalogOwner == null -> curPrompt.legacyOwnerAllowed && nextLegacy
                                            curPrompt.fromMarketCatalog && promptOwner == null && resolvedCatalogOwner != null ->
                                                currentDefaultForPrompt != null && resolvedCatalogOwner == currentDefaultForPrompt
                                            else -> false
                                        }
                                        if (!catalogBelongsToPrompt) {
                                            curPrompt
                                        } else {
                                            val freshDests = catalog.extensions
                                                .filter { it.renameFrom?.trim() == curPrompt.extensionId }
                                                .mapNotNull { it.id.trim().takeIf { id -> id.isNotEmpty() && id != curPrompt.extensionId } }
                                            val mergedDests = curPrompt.knownDestinationIds + freshDests
                                            if (mergedDests.size != curPrompt.knownDestinationIds.size) {
                                                curPrompt.copy(
                                                    catalogDestinationId = curPrompt.catalogDestinationId ?: freshDests.firstOrNull(),
                                                    knownDestinationIds = mergedDests,
                                                )
                                            } else {
                                                curPrompt
                                            }
                                        }
                                    }
                                    current.copy(
                                        extensionMarkets = prevM.copy(
                                            catalog = catalog,
                                            catalogOwner = resolvedCatalogOwner,
                                            catalogLegacyAllowed = nextLegacy,
                                            marketOwnerEpoch = if (ownerChanged) prevM.marketOwnerEpoch + 1L else prevM.marketOwnerEpoch,
                                            selectedMarketId = keepMarket,
                                            catalogLoading = false,
                                            catalogError = null,
                                            uninstallPrompt = enrichedPrompt,
                                        ),
                                    )
                                }
                            }
                        }.onFailure { failure ->
                            state.update { current ->
                                current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        catalogLoading = false,
                                        catalogError = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                    ),
                                )
                            }
                        }
                    }
                }
                if (refetchWithoutDroppedMarket || refetchUnderConcreteOwner) {
                    refreshCatalog(forceRefresh = forceRefresh, debounce = false, expectedHubGen = hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && catalogSeq == seq) {
                        catalogJob = null
                        catalogRequireLegacy = false
                        if (state.value.extensionMarkets.catalogLoading) {
                            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(catalogLoading = false)) }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && catalogSeq == seq) {
                if (job.isActive) catalogJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Market Registry Mutations (Add, Refresh, Set/Clear Write-Only Token, Remove) ----

    fun addMarket(
        spec: String,
        token: String? = null,
        expectedHubGen: Long? = null,
        expectedOwner: String? = null,
        expectedOwnerEpoch: Long? = null,
    ) {
        val cleanSpec = spec.trim()
        val cleanToken = token?.trim()?.takeIf(String::isNotEmpty)
        if (cleanSpec.isEmpty()) return
        runMarketMutation(
            expectedHubGen = expectedHubGen,
            expectedOwner = expectedOwner,
            expectedOwnerEpoch = expectedOwnerEpoch,
            demoAction = {
                val markets = ensureDemoMarketsLocked()
                val newId = "custom-${demoMarketSeq++}"
                val name = cleanSpec.substringAfterLast('/').ifBlank { cleanSpec }
                markets += ExtensionMarket(
                    id = newId,
                    spec = cleanSpec,
                    name = name,
                    hasToken = cleanToken != null,
                    extensions = 0,
                    fetchedAt = nowProvider().toString(),
                    signature = MarketSignature(state = "unsigned"),
                    official = false,
                )
            },
            liveAction = { api -> api.addMarket(cleanSpec, cleanToken) },
            legacyHttpSpec = LegacyHttpSpec(
                pathSegments = listOf("api", "v1", "extensions", "-", "markets"),
                method = "POST",
                body = buildJsonObject {
                    put("spec", cleanSpec)
                    cleanToken?.let { put("token", it) }
                },
            ),
            notice = SpatialMarketNoticeKind.MarketAdded,
            bumpAddEpoch = true,
        )
    }

    fun refreshMarket(
        marketId: String,
        expectedHubGen: Long? = null,
        expectedOwner: String? = null,
        expectedOwnerEpoch: Long? = null,
    ) {
        val cleanId = marketId.trim()
        if (cleanId.isEmpty()) return
        runMarketMutation(
            expectedHubGen = expectedHubGen,
            expectedOwner = expectedOwner,
            expectedOwnerEpoch = expectedOwnerEpoch,
            demoAction = {
                val markets = ensureDemoMarketsLocked()
                val idx = markets.indexOfFirst { it.id == cleanId }
                if (idx >= 0) {
                    markets[idx] = markets[idx].copy(fetchedAt = nowProvider().toString(), error = null)
                }
            },
            liveAction = { api -> api.refreshMarket(cleanId) },
            legacyHttpSpec = LegacyHttpSpec(
                pathSegments = listOf("api", "v1", "extensions", "-", "markets", cleanId, "refresh"),
                method = "POST",
                body = JsonObject(emptyMap()),
            ),
            notice = SpatialMarketNoticeKind.MarketRefreshed,
        )
    }

    fun setMarketToken(
        marketId: String,
        token: String,
        expectedHubGen: Long? = null,
        expectedOwner: String? = null,
        expectedOwnerEpoch: Long? = null,
    ) {
        val cleanId = marketId.trim()
        val cleanToken = token.trim()
        if (cleanId.isEmpty()) return
        val notice = if (cleanToken.isEmpty()) {
            SpatialMarketNoticeKind.MarketTokenCleared
        } else {
            SpatialMarketNoticeKind.MarketTokenSaved
        }
        runMarketMutation(
            expectedHubGen = expectedHubGen,
            expectedOwner = expectedOwner,
            expectedOwnerEpoch = expectedOwnerEpoch,
            demoAction = {
                val markets = ensureDemoMarketsLocked()
                val idx = markets.indexOfFirst { it.id == cleanId }
                if (idx >= 0) {
                    markets[idx] = markets[idx].copy(hasToken = cleanToken.isNotEmpty(), error = null)
                }
            },
            liveAction = { api -> api.setMarketToken(cleanId, cleanToken) },
            legacyHttpSpec = LegacyHttpSpec(
                pathSegments = listOf("api", "v1", "extensions", "-", "markets", cleanId, "token"),
                method = "PUT",
                body = buildJsonObject { put("token", cleanToken) },
            ),
            notice = notice,
            bumpTokenEpoch = true,
        )
    }

    fun removeMarket(
        marketId: String,
        expectedHubGen: Long? = null,
        expectedOwner: String? = null,
        expectedOwnerEpoch: Long? = null,
    ) {
        val cleanId = marketId.trim()
        if (cleanId.isEmpty()) return
        runMarketMutation(
            expectedHubGen = expectedHubGen,
            expectedOwner = expectedOwner,
            expectedOwnerEpoch = expectedOwnerEpoch,
            demoAction = {
                val markets = ensureDemoMarketsLocked()
                markets.removeAll { it.id == cleanId && !it.official }
            },
            liveAction = { api -> api.removeMarket(cleanId) },
            legacyHttpSpec = LegacyHttpSpec(
                pathSegments = listOf("api", "v1", "extensions", "-", "markets", cleanId),
                method = "DELETE",
            ),
            notice = SpatialMarketNoticeKind.MarketRemoved,
        )
    }

    private fun runMarketMutation(
        expectedHubGen: Long?,
        expectedOwner: String? = null,
        expectedOwnerEpoch: Long? = null,
        demoAction: () -> Unit,
        liveAction: suspend (ExtensionManagement) -> Unit,
        legacyHttpSpec: LegacyHttpSpec,
        notice: SpatialMarketNoticeKind,
        bumpAddEpoch: Boolean = false,
        bumpTokenEpoch: Boolean = false,
    ) {
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val pinnedOwnerAtStart: String?
        val requireLegacyAtDispatch: Boolean
        var shouldRefreshStaleCatalog = false
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (state.value.extensionMarkets.marketActionBusy || marketActionJob?.isActive == true) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            // R40-P1-3 / R42-P1-1 / R43-P1-2: Bind every registry write (add/refresh/token/remove) to the concrete
            // manager AND owner epoch displayed in Market; require legacy-originated actions to remain legacy!
            val normExpected = SpatialAssistantGovernanceModel.normalizeManager(expectedOwner)
            val cachedCatalog = state.value.extensionMarkets.catalog
            val cachedCatalogOwner = SpatialAssistantGovernanceModel.normalizeManager(state.value.extensionMarkets.catalogOwner)
            val catalogLegacyAllowed = state.value.extensionMarkets.catalogLegacyAllowed
            val currentDefault = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = isDemo)
            val legacyOriginated = !isDemo && normExpected == null && cachedCatalogOwner == null && catalogLegacyAllowed
            val staleEpoch = !isDemo && expectedOwnerEpoch != null && expectedOwnerEpoch != state.value.extensionMarkets.marketOwnerEpoch
            val legacyBecameConcrete = legacyOriginated && (currentDefault != null || hasMultiManagerSignalsLocked())
            if (staleEpoch || legacyBecameConcrete) {
                shouldRefreshStaleCatalog = true
                state.update { current ->
                    current.copy(
                        extensionMarkets = current.extensionMarkets.copy(
                            catalog = null,
                            catalogOwner = null,
                            catalogLegacyAllowed = false,
                            marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                            feedback = SpatialMarketFeedback(
                                noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                isError = true,
                            ),
                        ),
                    )
                }
                pinnedOwnerAtStart = null
                requireLegacyAtDispatch = false
                seq = 0L
            } else if (!isDemo && normExpected != null) {
                val ownerChanged = (cachedCatalogOwner != null && cachedCatalogOwner != normExpected) ||
                    (currentDefault != null && currentDefault != normExpected) ||
                    (cachedCatalogOwner == null && currentDefault == null)
                if (ownerChanged) {
                    shouldRefreshStaleCatalog = true
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                catalog = null,
                                catalogOwner = null,
                                catalogLegacyAllowed = false,
                                marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                feedback = SpatialMarketFeedback(
                                    noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                    isError = true,
                                ),
                            ),
                        )
                    }
                    pinnedOwnerAtStart = null
                    requireLegacyAtDispatch = false
                    seq = 0L
                } else {
                    pinnedOwnerAtStart = normExpected
                    requireLegacyAtDispatch = false
                    marketActionJob?.cancel()
                    seq = ++marketActionSeq
                    marketActionRequireLegacy = false
                    state.update {
                        it.copy(extensionMarkets = it.extensionMarkets.copy(marketActionBusy = true, feedback = null))
                    }
                }
            } else if (!isDemo && ((cachedCatalog != null && cachedCatalogOwner == null && !catalogLegacyAllowed) ||
                    (expectedOwnerEpoch != null && !catalogLegacyAllowed) ||
                    (cachedCatalogOwner == null && currentDefault == null && hasMultiManagerSignalsLocked()))
            ) {
                // R41-P1-1 / R42-P1-1: Never allow an ownerless catalog or unresolved UI draft (e.g. Add Market when
                // catalog failed before ownership resolved!) to dispatch credentials/removal to a newly discovered manager!
                state.update { current ->
                    current.copy(
                        extensionMarkets = current.extensionMarkets.copy(
                            feedback = SpatialMarketFeedback(
                                noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                isError = true,
                            ),
                        ),
                    )
                }
                return
            } else {
                pinnedOwnerAtStart = if (isDemo || legacyOriginated) null else (cachedCatalogOwner ?: currentDefault)
                requireLegacyAtDispatch = legacyOriginated
                marketActionJob?.cancel()
                seq = ++marketActionSeq
                marketActionRequireLegacy = requireLegacyAtDispatch
                state.update {
                    it.copy(extensionMarkets = it.extensionMarkets.copy(marketActionBusy = true, feedback = null))
                }
            }
        }
        if (shouldRefreshStaleCatalog) {
            refreshCatalog(forceRefresh = true, expectedHubGen = expectedHubGen)
            return
        }

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || marketActionSeq != seq) return
                demoAction()
                val query = state.value.extensionMarkets.searchQuery.trim()
                val marketId = state.value.extensionMarkets.selectedMarketId
                val catalog = buildDemoCatalogLocked(query, marketId)
                val keepMarket = marketId?.takeIf { id -> catalog.markets.any { it.id == id } }
                state.update { current ->
                    current.copy(
                        extensionMarkets = current.extensionMarkets.copy(
                            catalog = catalog,
                            selectedMarketId = keepMarket,
                            marketActionBusy = false,
                            marketAddEpoch = if (bumpAddEpoch) current.extensionMarkets.marketAddEpoch + 1L else current.extensionMarkets.marketAddEpoch,
                            marketTokenEpoch = if (bumpTokenEpoch) current.extensionMarkets.marketTokenEpoch + 1L else current.extensionMarkets.marketTokenEpoch,
                            feedback = SpatialMarketFeedback(noticeKind = notice),
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && marketActionSeq == seq) {
                    marketActionRequireLegacy = false
                    state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(marketActionBusy = false)) }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO) {
            var succeeded = false
            var reloadOnConcreteOwner = false
            var reloadAfterConcreteCancel = false
            try {
                // R40-P1-3 / R41-P1-1 / R43-P1-2 / R44-P1-2: Resolve concrete owner before dispatching registry writes
                // on non-legacy hubs, forbid legacy-originated drafts from rebinding to a newly discovered manager, and
                // atomically enqueue live legacy OkHttp writes inside `hubStorageLock`!
                val effectiveOwner = if (pinnedOwnerAtStart != null) {
                    pinnedOwnerAtStart
                } else {
                    when (val outcome = fetchConcreteDefaultManagerOutcome(hubGen, connection)) {
                        is ManagerDiscoveryOutcome.Resolved -> {
                            if (requireLegacyAtDispatch) {
                                synchronized(hubStorageLock) {
                                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && marketActionSeq == seq) {
                                        marketActionJob = null
                                        marketActionRequireLegacy = false
                                        reloadOnConcreteOwner = true
                                        state.update { current ->
                                            current.copy(
                                                extensionMarkets = current.extensionMarkets.copy(
                                                    catalog = null,
                                                    catalogOwner = null,
                                                    catalogLegacyAllowed = false,
                                                    marketActionBusy = false,
                                                    marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                                    feedback = SpatialMarketFeedback(
                                                        noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                                        isError = true,
                                                    ),
                                                ),
                                            )
                                        }
                                    }
                                }
                                if (reloadOnConcreteOwner) {
                                    refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                                }
                                return@launchTracked
                            }
                            outcome.owner
                        }
                        ManagerDiscoveryOutcome.LegacyUnsupported -> null
                        ManagerDiscoveryOutcome.Unresolved -> {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && marketActionSeq == seq) {
                                    marketActionJob = null
                                    marketActionRequireLegacy = false
                                    state.update { current ->
                                        current.copy(
                                            extensionMarkets = current.extensionMarkets.copy(
                                                marketActionBusy = false,
                                                feedback = SpatialMarketFeedback(
                                                    noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                                    isError = true,
                                                ),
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
                        marketActionSeq == seq
                    if (!stillValid) {
                        false
                    } else if (requireLegacyAtDispatch && (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked() || defaultManagerDiscovery?.isOwnershipInvalidatedLocked(hubGen) == true)) {
                        marketActionJob = null
                        marketActionRequireLegacy = false
                        reloadOnConcreteOwner = true
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    catalog = null,
                                    catalogOwner = null,
                                    catalogLegacyAllowed = false,
                                    marketActionBusy = false,
                                    marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                    feedback = SpatialMarketFeedback(
                                        noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                        isError = true,
                                    ),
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
                        executeAtomicLegacyHttp(
                            hubGen = hubGen,
                            connection = connection,
                            spec = legacyHttpSpec,
                            beforeEnqueueLocked = beforeLegacyEnqueueLocked,
                        )
                        Unit
                    } else {
                        if (requireLegacyAtDispatch) {
                            val allowed = synchronized(hubStorageLock) { beforeLegacyEnqueueLocked() }
                            if (!allowed) throw LegacyMarketDispatchAbortedException()
                            currentCoroutineContext().ensureActive()
                        }
                        withContext(requestManagerContext(effectiveOwner)) {
                            liveAction(api)
                        }
                    }
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is LegacyMarketDispatchAbortedException) {
                    if (reloadOnConcreteOwner) {
                        refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                    }
                    return@launchTracked
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || marketActionSeq != seq) {
                        return@launchTracked
                    }
                    marketActionJob = null
                    marketActionRequireLegacy = false
                    result.onSuccess {
                        succeeded = true
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    marketActionBusy = false,
                                    marketAddEpoch = if (bumpAddEpoch) current.extensionMarkets.marketAddEpoch + 1L else current.extensionMarkets.marketAddEpoch,
                                    marketTokenEpoch = if (bumpTokenEpoch) current.extensionMarkets.marketTokenEpoch + 1L else current.extensionMarkets.marketTokenEpoch,
                                    feedback = SpatialMarketFeedback(noticeKind = notice),
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        val missingManager = isNoManagerError(failure)
                        val unsupported = !missingManager && isRouteUnsupported(failure)
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    marketActionBusy = false,
                                    feedback = SpatialMarketFeedback(
                                        noticeKind = when {
                                            missingManager -> SpatialMarketNoticeKind.OwnerUnresolved
                                            unsupported -> SpatialMarketNoticeKind.Unsupported
                                            else -> null
                                        },
                                        detail = if (missingManager || unsupported) null else SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                if (succeeded) {
                    refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (marketActionCanceledByConcreteSeq == seq) {
                        marketActionCanceledByConcreteSeq = 0L
                        reloadAfterConcreteCancel = currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && marketActionSeq == seq) {
                        marketActionJob = null
                        marketActionRequireLegacy = false
                        if (state.value.extensionMarkets.marketActionBusy) {
                            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(marketActionBusy = false)) }
                        }
                    }
                }
                if (reloadAfterConcreteCancel) {
                    refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && marketActionSeq == seq) {
                if (job.isActive) marketActionJob = job
            } else {
                job.cancel()
            }
        }
    }

    // ---- Permission-Consent Preview, Install & Upgrade (Sync & Stepped Operations) ----

    fun startPreview(
        market: String,
        extensionId: String,
        upgradeOf: String? = null,
        expectedHubGen: Long? = null,
        targetOwner: String? = null,
        defaultManagerOnly: Boolean = false,
        expectedOwnerEpoch: Long? = null,
    ) {
        val cleanMarket = market.trim()
        val cleanId = extensionId.trim()
        val cleanUpgradeOf = upgradeOf?.trim()?.takeIf(String::isNotEmpty)
        if (cleanMarket.isEmpty() || cleanId.isEmpty()) return
        val hubGen: Long
        val seq: Long
        val connection: OkHttpHubConnection?
        val isDemo: Boolean
        val useStepped: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val startedTargetOwner: String?
        val requireLegacyAtStart: Boolean
        var shouldRefreshStaleCatalog = false
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isBusyWithInstallOrUninstallLocked()) return
            connection = activeLiveConnectionLocked()
            isDemo = isDemoLocked()
            useStepped = !isDemo && "extension_operations" in state.value.hubFeatures
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            val legacyMarketStart = !isDemo && defaultManagerOnly &&
                SpatialAssistantGovernanceModel.normalizeManager(targetOwner) == null &&
                SpatialAssistantGovernanceModel.normalizeManager(state.value.extensionMarkets.catalogOwner) == null &&
                state.value.extensionMarkets.catalogLegacyAllowed
            // R47-P2-1: An Upgrade started from an open ownerless legacy detail before concrete discovery MUST also
            // set `requireLegacyAtStart = true` so if `startPreview`'s own `/managers` request discovers concrete
            // manager B, it rejects with CatalogOwnerChanged instead of immediately adopting B!
            val targetDetailIdForStart = cleanUpgradeOf ?: cleanId
            val selExtForStart = state.value.extensions
            val legacyDetailStart = !isDemo && !defaultManagerOnly &&
                SpatialAssistantGovernanceModel.normalizeManager(targetOwner) == null &&
                selExtForStart.selectedExtensionId == targetDetailIdForStart &&
                selExtForStart.selectedDetail != null &&
                SpatialAssistantGovernanceModel.normalizeManager(selExtForStart.selectedExtensionManager) == null &&
                SpatialAssistantGovernanceModel.normalizeManager(selExtForStart.selectedDetail.extension.manager) == null
            // R41-P1-2 / R43-P1-2: Reject stale Market row preview callbacks captured before a catalog invalidation,
            // owner switch, or legacy-to-concrete manager discovery!
            if (defaultManagerOnly && !isDemo) {
                val cachedCatalog = state.value.extensionMarkets.catalog
                val cachedCatalogOwner = SpatialAssistantGovernanceModel.normalizeManager(state.value.extensionMarkets.catalogOwner)
                val currentDefault = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                val normTargetOwner = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
                val staleEpoch = expectedOwnerEpoch != null && expectedOwnerEpoch != state.value.extensionMarkets.marketOwnerEpoch
                val staleExplicitOwner = normTargetOwner != null && (
                    cachedCatalog == null ||
                        (cachedCatalogOwner != null && cachedCatalogOwner != normTargetOwner) ||
                        (currentDefault != null && currentDefault != normTargetOwner) ||
                        (cachedCatalogOwner == null && currentDefault == null)
                    )
                val staleCachedCatalog = cachedCatalog != null && (
                    (cachedCatalogOwner != null && cachedCatalogOwner != currentDefault) ||
                        (cachedCatalogOwner == null && (currentDefault != null || hasMultiManagerSignalsLocked()))
                    )
                if (staleEpoch || staleExplicitOwner || staleCachedCatalog) {
                    shouldRefreshStaleCatalog = true
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                catalog = null,
                                catalogOwner = null,
                                catalogLegacyAllowed = false,
                                marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                feedback = SpatialMarketFeedback(
                                    noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
            }
            var rejectedOwnerlessDetail = false
            // R46-P2-1 / R48-P2-1: Reject detail-originated Upgrade when EITHER its captured `expectedOwnerEpoch` is
            // already stale (e.g. discovery closed the ownerless detail before Compose recomposed!) OR an open
            // ownerless legacy detail encounters a concrete manager or multi-manager parity signal!
            if (!defaultManagerOnly && !isDemo) {
                val normDetailTargetOwner = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
                val targetDetailId = cleanUpgradeOf ?: cleanId
                val staleDetailEpoch = normDetailTargetOwner == null &&
                    expectedOwnerEpoch != null &&
                    expectedOwnerEpoch != state.value.extensionMarkets.marketOwnerEpoch
                val selExtNow = state.value.extensions
                val selOwnerNow = SpatialAssistantGovernanceModel.normalizeManager(
                    selExtNow.selectedDetail?.extension?.manager ?: selExtNow.selectedExtensionManager,
                )
                val openOwnerlessMatches = selExtNow.selectedExtensionId == targetDetailId &&
                    selExtNow.selectedDetail != null &&
                    selOwnerNow == null
                val ownerlessDetailClosed = normDetailTargetOwner == null &&
                    expectedOwnerEpoch != null &&
                    !openOwnerlessMatches
                val ownerlessDetailInvalidated = normDetailTargetOwner == null &&
                    invalidateOwnerlessSelectedDetailIfConcreteLocked(hubGen, targetDetailId)
                if (staleDetailEpoch || ownerlessDetailClosed || ownerlessDetailInvalidated) {
                    rejectedOwnerlessDetail = true
                    val curM = state.value.extensionMarkets
                    val clearStaleCatalog = curM.catalogLegacyAllowed || curM.catalogOwner == null
                    shouldRefreshStaleCatalog = clearStaleCatalog && (curM.catalog != null || curM.activeTab == SpatialExtensionsTab.Market)
                    state.update { current ->
                        val prevM = current.extensionMarkets
                        current.copy(
                            extensionMarkets = prevM.copy(
                                catalog = if (clearStaleCatalog) null else prevM.catalog,
                                catalogOwner = if (clearStaleCatalog) null else prevM.catalogOwner,
                                catalogLegacyAllowed = if (clearStaleCatalog) false else prevM.catalogLegacyAllowed,
                                marketOwnerEpoch = prevM.marketOwnerEpoch + 1L,
                                feedback = SpatialMarketFeedback(
                                    noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
            }
            if (shouldRefreshStaleCatalog || rejectedOwnerlessDetail) {
                startedTargetOwner = null
                requireLegacyAtStart = false
                seq = 0L
            } else {
                // R38-P2-2 / R47-P2-1: Capture and persist the concrete target owner atomically at preview start so
                // consent, retry, and cancellation NEVER drift to a different default manager, and keep detail-originated
                // legacy upgrades pinned to legacy-only until proven!
                startedTargetOwner = if (isDemo) {
                    resolveConcreteDefaultOwnerLocked(hubGen, isDemo = true)
                } else if (legacyMarketStart || legacyDetailStart) {
                    null
                } else {
                    val (resolvedOwner, _) = resolveExtensionOwnerLocked(
                        hubGen = hubGen,
                        extensionId = cleanUpgradeOf ?: cleanId,
                        explicitOwner = targetOwner,
                        isDemo = false,
                        defaultManagerOnly = defaultManagerOnly || cleanUpgradeOf == null,
                    )
                    resolvedOwner
                }
                requireLegacyAtStart = legacyMarketStart || legacyDetailStart
                previewOpJob?.cancel()
                retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
                seq = ++previewOpSeq
                previewOpRequireLegacy = requireLegacyAtStart
                activeOperationIsLegacy = requireLegacyAtStart
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            previewTargetMarket = cleanMarket,
                            previewTargetId = cleanId,
                            previewUpgradeOf = cleanUpgradeOf,
                            previewTargetOwner = startedTargetOwner,
                            previewLegacyAllowed = false,
                            previewing = true,
                            activePreview = null,
                            previewConsentToken = 0L,
                            activeOperation = null,
                            activeOperationOwner = null,
                            feedback = null,
                        ),
                    )
                }
            }
        }
        if (shouldRefreshStaleCatalog) {
            refreshCatalog(forceRefresh = true, expectedHubGen = expectedHubGen)
            return
        }
        if (seq == 0L) return

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || previewOpSeq != seq) return
                val installedById = state.value.hubParity.extensions.associateBy { it.id }
                val catalogItem = SpatialExtensionMarketsModel.demoCatalogExtensions(installedById)
                    .firstOrNull { it.id == cleanId && it.market == cleanMarket }
                    ?: CatalogExtension(market = cleanMarket, id = cleanId, name = cleanId, version = "1.0.0")
                val preview = SpatialExtensionMarketsModel.demoPreview(catalogItem, cleanUpgradeOf, nowProvider())
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            previewing = false,
                            activePreview = preview,
                            previewConsentToken = nextPreviewConsentTokenLocked(it.extensionMarkets, preview),
                            previewLegacyAllowed = false,
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && previewOpSeq == seq) {
                    previewOpRequireLegacy = false
                    state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(previewing = false)) }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO) {
            var reloadAfterConcreteCancel = false
            try {
                // R39-P2-2 / R41-P1-1 / R43-P1-2 / R44-P1-2: On cold starts where default discovery has not run yet,
                // resolve the concrete default manager BEFORE launching a stepped operation or preview, forbid
                // legacy-originated catalog actions from rebinding to a newly discovered concrete owner, and atomically
                // enqueue live legacy OkHttp starts inside `hubStorageLock`!
                val effectiveStartOwner = startedTargetOwner ?: when (val outcome = fetchConcreteDefaultManagerOutcome(hubGen, connection)) {
                    is ManagerDiscoveryOutcome.Resolved -> {
                        if (requireLegacyAtStart) {
                            var reload = false
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                    previewOpJob = null
                                    previewOpRequireLegacy = false
                                    invalidateOwnerlessSelectedDetailIfConcreteLocked(hubGen, cleanUpgradeOf ?: cleanId)
                                    reload = true
                                    state.update { current ->
                                        current.copy(
                                            extensionMarkets = current.extensionMarkets.copy(
                                                catalog = null,
                                                catalogOwner = null,
                                                catalogLegacyAllowed = false,
                                                previewing = false,
                                                previewLegacyAllowed = false,
                                                marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                                feedback = SpatialMarketFeedback(
                                                    noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                                    isError = true,
                                                ),
                                            ),
                                        )
                                    }
                                }
                            }
                            if (reload) {
                                refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                            }
                            return@launchTracked
                        }
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                state.update { cur ->
                                    cur.copy(extensionMarkets = cur.extensionMarkets.copy(previewTargetOwner = outcome.owner))
                                }
                            }
                        }
                        outcome.owner
                    }
                    ManagerDiscoveryOutcome.LegacyUnsupported -> null
                    ManagerDiscoveryOutcome.Unresolved -> {
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                previewOpJob = null
                                previewOpRequireLegacy = false
                                state.update { current ->
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            previewing = false,
                                            feedback = SpatialMarketFeedback(
                                                noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                        return@launchTracked
                    }
                }
                val effectiveLegacyStart = requireLegacyAtStart || effectiveStartOwner == null
                var reloadAfterDiscovery = false
                val beforeLegacyStartLocked: () -> Boolean = {
                    val stillValid = currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        previewOpSeq == seq
                    if (!stillValid) {
                        false
                    } else if (effectiveLegacyStart && (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked() || defaultManagerDiscovery?.isOwnershipInvalidatedLocked(hubGen) == true)) {
                        previewOpJob = null
                        previewOpRequireLegacy = false
                        reloadAfterDiscovery = true
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    catalog = null,
                                    catalogOwner = null,
                                    catalogLegacyAllowed = false,
                                    previewing = false,
                                    previewLegacyAllowed = false,
                                    marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                    feedback = SpatialMarketFeedback(
                                        noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                        false
                    } else {
                        true
                    }
                }
                if (effectiveLegacyStart) {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                            previewOpRequireLegacy = true
                        }
                    }
                }
                if (useStepped) {
                    val startRes = runCatching {
                        if (effectiveLegacyStart && apiProvider == null && connection != null) {
                            val body = executeAtomicLegacyHttp(
                                hubGen = hubGen,
                                connection = connection,
                                spec = LegacyHttpSpec(
                                    pathSegments = listOf("api", "v1", "extensions", "-", "catalog", "preview"),
                                    method = "POST",
                                    body = buildJsonObject {
                                        put("market", cleanMarket)
                                        put("extension", cleanId)
                                        put("async", true)
                                    },
                                ),
                                beforeEnqueueLocked = beforeLegacyStartLocked,
                            )
                            decodeAcceptedOperation(body)
                        } else {
                            if (effectiveLegacyStart) {
                                val allowed = synchronized(hubStorageLock) { beforeLegacyStartLocked() }
                                if (!allowed) throw LegacyMarketDispatchAbortedException()
                                currentCoroutineContext().ensureActive()
                            }
                            withContext(requestManagerContext(effectiveStartOwner)) {
                                api.startFromMarket(cleanMarket, cleanId)
                            }
                        }
                    }
                    val err = startRes.exceptionOrNull()
                    if (err is CancellationException) throw err
                    if (err is LegacyMarketDispatchAbortedException) {
                        if (reloadAfterDiscovery) {
                            refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                        }
                        return@launchTracked
                    }
                    val started = startRes.getOrElse { failure ->
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                previewOpJob = null
                                previewOpRequireLegacy = false
                                state.update { current ->
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            previewing = false,
                                            feedback = SpatialMarketFeedback(
                                                detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                        return@launchTracked
                    }
                    val opOwner = SpatialAssistantGovernanceModel.normalizeManager(started.manager) ?: effectiveStartOwner
                    val stampedStarted = if (started.manager.isNullOrBlank() && opOwner != null) {
                        started.copy(manager = opOwner)
                    } else {
                        started
                    }
                    // R45-P2-5: Atomically adopt `started` into `activeOperation` BEFORE entering `pollOperationUntilStop`
                    // so live Running / Succeeded pushes arriving while a missing-preview consent GET is suspended are
                    // NEVER dropped due to `activeOperation == null`!
                    synchronized(hubStorageLock) {
                        if (agreeOrRetryPostInFlightSeq == seq) agreeOrRetryPostInFlightSeq = 0L
                        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) {
                            return@launchTracked
                        }
                        val isLegacyOp = effectiveLegacyStart && opOwner == null
                        activeOperationIsLegacy = isLegacyOp
                        val (consistentStartedPreview, startedAuthPreviewId) = sanitizeNeedsConsentPreview(stampedStarted)
                        val sanitizedStarted = if (consistentStartedPreview == null && stampedStarted.preview != null) {
                            stampedStarted.copy(preview = null)
                        } else {
                            stampedStarted
                        }
                        if (sanitizedStarted.state == ExtensionOperation.NeedsConsent) {
                            recordObservedConsentPreviewIdLocked(sanitizedStarted.id, startedAuthPreviewId)
                        } else {
                            clearObservedConsentPreviewIdLocked()
                        }
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    activeOperation = sanitizedStarted,
                                    activeOperationOwner = opOwner,
                                    activePreview = consistentStartedPreview,
                                    previewConsentToken = nextPreviewConsentTokenLocked(current.extensionMarkets, consistentStartedPreview),
                                    previewLegacyAllowed = consistentStartedPreview != null && isLegacyOp,
                                    previewing = sanitizedStarted.state == ExtensionOperation.NeedsConsent && consistentStartedPreview == null,
                                ),
                            )
                        }
                    }
                    pollOperationUntilStop(
                        api = api,
                        initial = stampedStarted,
                        hubGen = hubGen,
                        connection = connection,
                        seq = seq,
                        isUpgrade = cleanUpgradeOf != null,
                        targetOwner = opOwner,
                        legacyOrigin = effectiveLegacyStart && opOwner == null,
                        expectedPreviewId = sanitizeNeedsConsentPreview(stampedStarted).second,
                    )
                } else {
                    val result = runCatching {
                        if (effectiveLegacyStart && apiProvider == null && connection != null) {
                            val body = executeAtomicLegacyHttp(
                                hubGen = hubGen,
                                connection = connection,
                                spec = LegacyHttpSpec(
                                    pathSegments = listOf("api", "v1", "extensions", "-", "catalog", "preview"),
                                    method = "POST",
                                    body = buildJsonObject {
                                        put("market", cleanMarket)
                                        put("extension", cleanId)
                                    },
                                ),
                                beforeEnqueueLocked = beforeLegacyStartLocked,
                            )
                            decodePreview(body)
                        } else {
                            if (effectiveLegacyStart) {
                                val allowed = synchronized(hubStorageLock) { beforeLegacyStartLocked() }
                                if (!allowed) throw LegacyMarketDispatchAbortedException()
                                currentCoroutineContext().ensureActive()
                            }
                            withContext(requestManagerContext(effectiveStartOwner)) {
                                api.previewFromMarket(cleanMarket, cleanId)
                            }
                        }
                    }
                    val err = result.exceptionOrNull()
                    if (err is CancellationException) throw err
                    if (err is LegacyMarketDispatchAbortedException) {
                        if (reloadAfterDiscovery) {
                            refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                        }
                        return@launchTracked
                    }
                    synchronized(hubStorageLock) {
                        if (agreeOrRetryPostInFlightSeq == seq) agreeOrRetryPostInFlightSeq = 0L
                        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) {
                            return@launchTracked
                        }
                        previewOpJob = null
                        previewOpRequireLegacy = false
                        result.onSuccess { preview ->
                            state.update {
                                it.copy(
                                    extensionMarkets = it.extensionMarkets.copy(
                                        previewing = false,
                                        activePreview = preview,
                                        previewConsentToken = nextPreviewConsentTokenLocked(it.extensionMarkets, preview),
                                        previewLegacyAllowed = effectiveStartOwner == null,
                                    ),
                                )
                            }
                        }.onFailure { failure ->
                            state.update { current ->
                                current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        previewing = false,
                                        previewLegacyAllowed = false,
                                        feedback = SpatialMarketFeedback(
                                            detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (agreeOrRetryPostInFlightSeq == seq) agreeOrRetryPostInFlightSeq = 0L
                    if (previewOpCanceledByConcreteSeq == seq) {
                        previewOpCanceledByConcreteSeq = 0L
                        reloadAfterConcreteCancel = currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                        previewOpJob = null
                        previewOpRequireLegacy = false
                        if (state.value.extensionMarkets.previewing) {
                            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(previewing = false)) }
                        }
                    }
                }
                if (reloadAfterConcreteCancel) {
                    refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                if (job.isActive) previewOpJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun confirmPreview(
        expectedHubGen: Long? = null,
        expectedConsent: SpatialPreviewConsent? = null,
    ) {
        val hubGen: Long
        val seq: Long
        val preview: ExtensionPreview
        val confirmedConsent: SpatialPreviewConsent
        val upgradeOf: String?
        val existingOp: ExtensionOperation?
        val connection: OkHttpHubConnection?
        val startRoute: persona.core.hub.HubRoute?
        val startSocketGen: Long?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val dispatchTargetOwner: String?
        val requireLegacyAtConfirm: Boolean
        var shouldReloadStaleCatalog = false
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val m = state.value.extensionMarkets
            if (m.committingPreview || m.previewing || m.cancelingOperation || m.uninstalling) return
            if (m.activeOperation != null && m.activeOperation.state != ExtensionOperation.NeedsConsent) return
            val active = m.activePreview ?: return
            // R59-P1-3: Bind preview confirmation strictly to the rendered preview ID, extension identity, target
            // owner, upgrade target, and monotonic consent token so a stale callback can NEVER authorize a replacement!
            val liveConsent = m.activePreviewConsent ?: return
            if (expectedConsent == null || expectedConsent != liveConsent) return
            confirmedConsent = liveConsent
            if (!SpatialExtensionMarketsModel.canConfirmPreview(active, nowProvider())) {
                val expired = SpatialExtensionMarketsModel.isPreviewExpired(active, nowProvider())
                if (expired) {
                    state.update {
                        it.copy(
                            extensionMarkets = it.extensionMarkets.copy(
                                activePreview = null,
                                previewConsentToken = 0L,
                                previewLegacyAllowed = false,
                                feedback = SpatialMarketFeedback(
                                    noticeKind = SpatialMarketNoticeKind.PreviewExpired,
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
                return
            }
            preview = active
            upgradeOf = m.previewUpgradeOf ?: if (active.upgrade) active.manifest?.id?.takeIf(String::isNotBlank) else null
            existingOp = m.activeOperation
            connection = activeLiveConnectionLocked()
            startRoute = connection?.route?.value
            startSocketGen = connection?.currentHello?.value?.generation
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            // R38-P2-2 / R44-P1-3 / R45-P2-1: Prefer explicit start/operation owner, check `previewLegacyAllowed`
            // BEFORE any `upgradeOf` parity fallback so a newer B/X listing can NEVER hijack a legacy upgrade preview!
            val explicitCapturedOwner = SpatialAssistantGovernanceModel.normalizeManager(m.activeOperationOwner)
                ?: SpatialAssistantGovernanceModel.normalizeManager(existingOp?.manager)
                ?: SpatialAssistantGovernanceModel.normalizeManager(m.previewTargetOwner)
            val legacyPreview = !isDemo && explicitCapturedOwner == null && m.previewLegacyAllowed
            val concreteCapturedOwner = explicitCapturedOwner
                ?: if (!legacyPreview) upgradeOf?.let { resolveExtensionOwnerLocked(hubGen, it, explicitOwner = null, isDemo = isDemo).first } else null
            val currentDefault = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = isDemo)
            if (!isDemo && concreteCapturedOwner == null) {
                if (legacyPreview && (currentDefault != null || hasMultiManagerSignalsLocked())) {
                    shouldReloadStaleCatalog = true
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                catalog = null,
                                catalogOwner = null,
                                catalogLegacyAllowed = false,
                                activePreview = null,
                                previewConsentToken = 0L,
                                previewLegacyAllowed = false,
                                previewTargetMarket = null,
                                previewTargetId = null,
                                previewUpgradeOf = null,
                                previewTargetOwner = null,
                                marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                feedback = SpatialMarketFeedback(
                                    noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                    isError = true,
                                ),
                            ),
                        )
                    }
                    dispatchTargetOwner = null
                    requireLegacyAtConfirm = false
                    seq = 0L
                } else if (!legacyPreview && currentDefault == null && hasMultiManagerSignalsLocked()) {
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                feedback = SpatialMarketFeedback(
                                    noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                    isError = true,
                                ),
                            ),
                        )
                    }
                    return
                } else {
                    dispatchTargetOwner = if (legacyPreview) null else currentDefault
                    requireLegacyAtConfirm = legacyPreview || dispatchTargetOwner == null
                    previewOpJob?.cancel()
                    seq = ++previewOpSeq
                    previewOpRequireLegacy = requireLegacyAtConfirm
                    agreeOrRetryPostInFlightSeq = seq
                    state.update {
                        it.copy(
                            extensionMarkets = it.extensionMarkets.copy(
                                committingPreview = true,
                                feedback = null,
                            ),
                        )
                    }
                }
            } else {
                dispatchTargetOwner = concreteCapturedOwner
                requireLegacyAtConfirm = false
                previewOpJob?.cancel()
                seq = ++previewOpSeq
                previewOpRequireLegacy = false
                agreeOrRetryPostInFlightSeq = seq
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            committingPreview = true,
                            feedback = null,
                        ),
                    )
                }
            }
        }
        if (shouldReloadStaleCatalog) {
            refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
            return
        }

        if (isDemo) {
            var demoMutatedId: String? = null
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || previewOpSeq != seq) return
                demoMutatedId = applyDemoInstallOrUpgradeLocked(preview, upgradeOf)
            }
            demoMutatedId?.let { notifyExtensionMutated(hubGen, it, dispatchTargetOwner) }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && previewOpSeq == seq) {
                    previewOpRequireLegacy = false
                    state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(committingPreview = false)) }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO) {
            var reloadAfterConcreteCancel = false
            try {
                var reloadOnConcreteOwner = false
                if (requireLegacyAtConfirm) {
                    when (fetchConcreteDefaultManagerOutcome(hubGen, connection)) {
                        is ManagerDiscoveryOutcome.Resolved -> {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                    previewOpJob = null
                                    previewOpRequireLegacy = false
                                    reloadOnConcreteOwner = true
                                    state.update { current ->
                                        current.copy(
                                            extensionMarkets = current.extensionMarkets.copy(
                                                catalog = null,
                                                catalogOwner = null,
                                                catalogLegacyAllowed = false,
                                                committingPreview = false,
                                                activePreview = null,
                                                previewConsentToken = 0L,
                                                previewLegacyAllowed = false,
                                                previewTargetMarket = null,
                                                previewTargetId = null,
                                                previewUpgradeOf = null,
                                                previewTargetOwner = null,
                                                marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                                feedback = SpatialMarketFeedback(
                                                    noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                                    isError = true,
                                                ),
                                            ),
                                        )
                                    }
                                }
                            }
                            if (reloadOnConcreteOwner) {
                                refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                            }
                            return@launchTracked
                        }
                        ManagerDiscoveryOutcome.Unresolved -> {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                    previewOpJob = null
                                    previewOpRequireLegacy = false
                                    state.update { current ->
                                        current.copy(
                                            extensionMarkets = current.extensionMarkets.copy(
                                                committingPreview = false,
                                                feedback = SpatialMarketFeedback(
                                                    noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                                    isError = true,
                                                ),
                                            ),
                                        )
                                    }
                                }
                            }
                            return@launchTracked
                        }
                        ManagerDiscoveryOutcome.LegacyUnsupported -> Unit
                    }
                }
                val beforeLegacyConfirmLocked: () -> Boolean = {
                    val stillValid = currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        previewOpSeq == seq &&
                        state.value.extensionMarkets.activePreviewConsent == confirmedConsent
                    if (!stillValid) {
                        false
                    } else if (requireLegacyAtConfirm && (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked() || defaultManagerDiscovery?.isOwnershipInvalidatedLocked(hubGen) == true)) {
                        previewOpJob = null
                        previewOpRequireLegacy = false
                        reloadOnConcreteOwner = true
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    catalog = null,
                                    catalogOwner = null,
                                    catalogLegacyAllowed = false,
                                    committingPreview = false,
                                    activePreview = null,
                                    previewConsentToken = 0L,
                                    previewLegacyAllowed = false,
                                    previewTargetMarket = null,
                                    previewTargetId = null,
                                    previewUpgradeOf = null,
                                    previewTargetOwner = null,
                                    marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                    feedback = SpatialMarketFeedback(
                                        noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                        false
                    } else {
                        true
                    }
                }
                if (existingOp != null && existingOp.state == ExtensionOperation.NeedsConsent) {
                    val agreeRes = runCatching {
                        val agreePath = if (upgradeOf != null) {
                            listOf("api", "v1", "extensions", upgradeOf, "-", "upgrade")
                        } else {
                            listOf("api", "v1", "extensions", "-", "install")
                        }
                        val agreeBody = JsonObject(agreedPreviewJson(preview) + ("async" to JsonPrimitive(true)))
                        if (apiProvider == null && connection != null) {
                            val body = if (requireLegacyAtConfirm) {
                                executeAtomicLegacyHttp(
                                    hubGen = hubGen,
                                    connection = connection,
                                    spec = LegacyHttpSpec(
                                        pathSegments = agreePath,
                                        method = "POST",
                                        body = agreeBody,
                                    ),
                                    beforeEnqueueLocked = beforeLegacyConfirmLocked,
                                    beforeEnqueueTestHook = onBeforeConfirmEnqueueForTest,
                                )
                            } else {
                                executeAtomicConfirmHttp(
                                    hubGen = hubGen,
                                    connection = connection,
                                    expectedRoute = startRoute,
                                    expectedSocketGen = startSocketGen,
                                    pathSegments = agreePath,
                                    body = agreeBody,
                                    targetOwner = dispatchTargetOwner,
                                    beforeEnqueueLocked = beforeLegacyConfirmLocked,
                                )
                            }
                            decodeAcceptedOperation(body)
                        } else {
                            executeAtomicConfirmApiCall(
                                hubGen = hubGen,
                                connection = connection,
                                seq = seq,
                                dispatchTargetOwner = dispatchTargetOwner,
                                beforeConfirmLocked = beforeLegacyConfirmLocked,
                            ) {
                                api.agree(preview, upgradeOf)
                            }
                        }
                    }
                    val err = agreeRes.exceptionOrNull()
                    if (err is CancellationException) throw err
                    if (err is LegacyMarketDispatchAbortedException) {
                        if (reloadOnConcreteOwner) {
                            refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                        }
                        return@launchTracked
                    }
                    val resumed = agreeRes.getOrElse { failure ->
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                previewOpJob = null
                                previewOpRequireLegacy = false
                                state.update { current ->
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            committingPreview = false,
                                            feedback = SpatialMarketFeedback(
                                                detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                        return@launchTracked
                    }
                    val opOwner = SpatialAssistantGovernanceModel.normalizeManager(resumed.manager)
                        ?: SpatialAssistantGovernanceModel.normalizeManager(existingOp.manager)
                        ?: dispatchTargetOwner
                    val stampedResumed = if (resumed.manager.isNullOrBlank() && opOwner != null) {
                        resumed.copy(manager = opOwner)
                    } else {
                        resumed
                    }
                    synchronized(hubStorageLock) {
                        if (agreeOrRetryPostInFlightSeq == seq) agreeOrRetryPostInFlightSeq = 0L
                        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) {
                            return@launchTracked
                        }
                        val (consistentResumedPreview, resumedAuthPreviewId) = sanitizeNeedsConsentPreview(stampedResumed)
                        val sanitizedResumed = if (consistentResumedPreview == null && stampedResumed.preview != null) {
                            stampedResumed.copy(preview = null)
                        } else {
                            stampedResumed
                        }
                        if (sanitizedResumed.state == ExtensionOperation.NeedsConsent) {
                            recordObservedConsentPreviewIdLocked(sanitizedResumed.id, resumedAuthPreviewId)
                        } else {
                            clearObservedConsentPreviewIdLocked()
                        }
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    activeOperation = sanitizedResumed,
                                    activeOperationOwner = opOwner,
                                    activePreview = consistentResumedPreview,
                                    previewConsentToken = nextPreviewConsentTokenLocked(current.extensionMarkets, consistentResumedPreview),
                                    previewLegacyAllowed = consistentResumedPreview != null && requireLegacyAtConfirm && opOwner == null,
                                    previewing = sanitizedResumed.state == ExtensionOperation.NeedsConsent && consistentResumedPreview == null,
                                ),
                            )
                        }
                    }
                    pollOperationUntilStop(
                        api = api,
                        initial = stampedResumed,
                        hubGen = hubGen,
                        connection = connection,
                        seq = seq,
                        isUpgrade = upgradeOf != null || preview.upgrade,
                        targetOwner = opOwner,
                        legacyOrigin = requireLegacyAtConfirm && opOwner == null,
                        expectedPreviewId = sanitizeNeedsConsentPreview(stampedResumed).second,
                    )
                } else {
                    val result = runCatching {
                        val installPath = if (upgradeOf != null) {
                            listOf("api", "v1", "extensions", upgradeOf, "-", "upgrade")
                        } else {
                            listOf("api", "v1", "extensions", "-", "install")
                        }
                        val installBody = agreedPreviewJson(preview)
                        if (apiProvider == null && connection != null) {
                            val body = if (requireLegacyAtConfirm) {
                                executeAtomicLegacyHttp(
                                    hubGen = hubGen,
                                    connection = connection,
                                    spec = LegacyHttpSpec(
                                        pathSegments = installPath,
                                        method = "POST",
                                        body = installBody,
                                    ),
                                    beforeEnqueueLocked = beforeLegacyConfirmLocked,
                                    beforeEnqueueTestHook = onBeforeConfirmEnqueueForTest,
                                )
                            } else {
                                executeAtomicConfirmHttp(
                                    hubGen = hubGen,
                                    connection = connection,
                                    expectedRoute = startRoute,
                                    expectedSocketGen = startSocketGen,
                                    pathSegments = installPath,
                                    body = installBody,
                                    targetOwner = dispatchTargetOwner,
                                    beforeEnqueueLocked = beforeLegacyConfirmLocked,
                                )
                            }
                            decodeExtensionDetail(body)
                        } else {
                            executeAtomicConfirmApiCall(
                                hubGen = hubGen,
                                connection = connection,
                                seq = seq,
                                dispatchTargetOwner = dispatchTargetOwner,
                                beforeConfirmLocked = beforeLegacyConfirmLocked,
                            ) {
                                if (upgradeOf != null) api.upgrade(upgradeOf, preview)
                                else api.install(preview)
                            }
                        }
                    }
                    val err = result.exceptionOrNull()
                    if (err is CancellationException) throw err
                    if (err is LegacyMarketDispatchAbortedException) {
                        if (reloadOnConcreteOwner) {
                            refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                        }
                        return@launchTracked
                    }
                    var succeeded = false
                    var mutatedIds: List<String> = emptyList()
                    var resolvedOwner: String? = dispatchTargetOwner
                    var shouldRefreshCatalog = false
                    synchronized(hubStorageLock) {
                        if (agreeOrRetryPostInFlightSeq == seq) agreeOrRetryPostInFlightSeq = 0L
                        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) {
                            return@launchTracked
                        }
                        previewOpJob = null
                        previewOpRequireLegacy = false
                        result.onSuccess { detail ->
                            succeeded = true
                            val curM = state.value.extensionMarkets
                            // R46-P2-8: Notify BOTH canonical new ID AND `upgradeOf` / `previewUpgradeOf` so an open
                            // `old-id` detail pane reloads after synchronous renamed upgrades too!
                            mutatedIds = listOfNotNull(
                                detail.extension.id.trim().takeIf(String::isNotEmpty),
                                upgradeOf?.trim()?.takeIf(String::isNotEmpty),
                                preview.manifest?.id?.trim()?.takeIf(String::isNotEmpty),
                                curM.previewUpgradeOf?.trim()?.takeIf(String::isNotEmpty),
                                curM.previewTargetId?.trim()?.takeIf(String::isNotEmpty),
                            ).distinct()
                            resolvedOwner = SpatialAssistantGovernanceModel.normalizeManager(detail.extension.manager)
                                ?: dispatchTargetOwner
                            val currentDefaultOwner = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                            val notice = if (upgradeOf != null || preview.upgrade) {
                                SpatialMarketNoticeKind.Upgraded
                            } else {
                                SpatialMarketNoticeKind.Installed
                            }
                            // R44-P2-5: Clear stale cached catalog & fence any in-flight catalog GET atomically so
                            // already-completed Install/Upgrade rows never remain actionable if reload is slow/fails!
                            val catalogOwnerNorm = SpatialAssistantGovernanceModel.normalizeManager(curM.catalogOwner)
                            val catalogWasInFlight = curM.catalogLoading || catalogJob?.isActive == true
                            val affectsCatalog = resolvedOwner == null || catalogOwnerNorm == null || catalogOwnerNorm == resolvedOwner || catalogWasInFlight
                            val hadCatalogOrLoading = curM.catalog != null || catalogWasInFlight
                            if (affectsCatalog && hadCatalogOrLoading) {
                                catalogJob?.cancel(); catalogJob = null; catalogSeq++
                            }
                            onExtensionRowMutatedLocked(hubGen)
                            recordPositiveExtensionObservationLocked(hubGen, resolvedOwner, detail.extension.id)
                            recordNonUninstallCompletionLocked(hubGen, resolvedOwner, mutatedIds)
                            // R52-P2-2 / R53-P2-2 / R54-P2-3 / R55-P1-2: Invalidate ANY matching undispatched
                            // uninstallPrompt (resolving, resolved, OR queued before wire DELETE dispatch!)
                            val clearStaleUninstallPrompt = invalidateUndispatchedUninstallPromptIfMatchingLocked(
                                completedIds = mutatedIds.toSet(),
                                resolvedOwner = resolvedOwner,
                                currentDefaultOwner = currentDefaultOwner,
                            )
                            shouldRefreshCatalog = affectsCatalog && (hadCatalogOrLoading || curM.activeTab == SpatialExtensionsTab.Market)
                            state.update { current ->
                                current.copy(
                                    hubParity = upsertExtensionInParity(
                                        parity = current.hubParity,
                                        ext = detail.extension,
                                        targetOwner = resolvedOwner,
                                        currentDefaultOwner = currentDefaultOwner,
                                        replacedAliasId = upgradeOf?.takeIf { it != detail.extension.id },
                                    ),
                                    extensionMarkets = current.extensionMarkets.copy(
                                        catalog = if (affectsCatalog) null else current.extensionMarkets.catalog,
                                        catalogLoading = if (shouldRefreshCatalog) true else current.extensionMarkets.catalogLoading,
                                        committingPreview = false,
                                        activePreview = null,
                                        previewConsentToken = 0L,
                                        previewLegacyAllowed = false,
                                        activeOperation = null,
                                        activeOperationOwner = null,
                                        previewTargetMarket = null,
                                        previewTargetId = null,
                                        previewUpgradeOf = null,
                                        previewTargetOwner = null,
                                        uninstalling = if (clearStaleUninstallPrompt) false else current.extensionMarkets.uninstalling,
                                        uninstallPrompt = if (clearStaleUninstallPrompt) null else current.extensionMarkets.uninstallPrompt,
                                        feedback = SpatialMarketFeedback(noticeKind = notice),
                                    ),
                                )
                            }
                        }.onFailure { failure ->
                            state.update { current ->
                                current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        committingPreview = false,
                                        feedback = SpatialMarketFeedback(
                                            detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                    if (succeeded) {
                        mutatedIds.forEach { extId -> notifyExtensionMutated(hubGen, extId, resolvedOwner) }
                        onExtensionsChanged(hubGen)
                        if (shouldRefreshCatalog) {
                            refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
                        }
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (agreeOrRetryPostInFlightSeq == seq) agreeOrRetryPostInFlightSeq = 0L
                    if (previewOpCanceledByConcreteSeq == seq) {
                        previewOpCanceledByConcreteSeq = 0L
                        reloadAfterConcreteCancel = currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                        previewOpJob = null
                        previewOpRequireLegacy = false
                        if (state.value.extensionMarkets.committingPreview) {
                            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(committingPreview = false)) }
                        }
                    }
                }
                if (reloadAfterConcreteCancel) {
                    refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                if (job.isActive) previewOpJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun dismissPreview(expectedHubGen: Long? = null) {
        var delegateToConfirmedCancel = false
        synchronized(hubStorageLock) {
            val hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val m = state.value.extensionMarkets
            if (m.committingPreview || m.cancelingOperation) return
            val activeLiveOp = m.activeOperation?.takeIf { it.active }
            val api = if (isDemoLocked()) null else activeApiLocked(hubGen)
            // R43-P2-5: Route live stepped-operation consent-card Cancel through server-confirmed cancellation so
            // `409 cannot_cancel` (when another client already agreed) is never swallowed and live polling recovers!
            if (activeLiveOp != null && api != null) {
                delegateToConfirmedCancel = true
            } else {
                previewOpJob?.cancel(); previewOpJob = null; previewOpSeq++
                previewOpRequireLegacy = false
                activeOperationIsLegacy = false
                clearObservedConsentPreviewIdLocked()
                retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            previewing = false,
                            activePreview = null,
                            previewConsentToken = 0L,
                            previewLegacyAllowed = false,
                            activeOperation = null,
                            activeOperationOwner = null,
                            previewTargetMarket = null,
                            previewTargetId = null,
                            previewUpgradeOf = null,
                            previewTargetOwner = null,
                        ),
                    )
                }
            }
        }
        if (delegateToConfirmedCancel) {
            cancelActiveOperation(expectedHubGen)
        }
    }

    fun retryActiveOperation(expectedHubGen: Long? = null) {
        val hubGen: Long
        val seq: Long
        val op: ExtensionOperation
        val connection: OkHttpHubConnection?
        val scope: CoroutineScope
        val api: ExtensionManagement
        val dispatchOwner: String?
        val retryRequireLegacy: Boolean
        var reloadAfterOwnerlessRetryReject = false
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val m = state.value.extensionMarkets
            val curOp = m.activeOperation ?: return
            // R43-P2-8: Serialize retry against an in-flight uninstall or cancel so retry cannot overlap uninstall!
            if (!curOp.failed || !curOp.retryable || m.committingPreview || m.cancelingOperation ||
                m.uninstalling || uninstallJob?.isActive == true
            ) {
                return
            }
            op = curOp
            connection = activeLiveConnectionLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = activeApiLocked(hubGen) ?: return
            val explicitOpOwner = SpatialAssistantGovernanceModel.normalizeManager(m.activeOperationOwner)
                ?: SpatialAssistantGovernanceModel.normalizeManager(curOp.manager)
                ?: SpatialAssistantGovernanceModel.normalizeManager(m.previewTargetOwner)
            val currentDefault = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
            // R47-P2-3: An ownerless legacy failed operation MUST NOT retry onto a newly discovered concrete manager B,
            // AND must arm `previewOpRequireLegacy = true` BEFORE dispatching POST /retry so concrete discovery while
            // POST is in flight cancels the legacy retry instead of polling an orphaned operation against B!
            if (explicitOpOwner == null && activeOperationIsLegacy &&
                (currentDefault != null || hasMultiManagerSignalsLocked() || defaultManagerDiscovery?.isOwnershipInvalidatedLocked(hubGen) == true)
            ) {
                previewOpJob?.cancel(); previewOpJob = null; previewOpSeq++
                previewOpRequireLegacy = false
                activeOperationIsLegacy = false
                clearObservedConsentPreviewIdLocked()
                retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
                val clearStaleCatalog = m.catalogLegacyAllowed || m.catalogOwner == null
                reloadAfterOwnerlessRetryReject = clearStaleCatalog && (m.catalog != null || m.activeTab == SpatialExtensionsTab.Market)
                state.update { current ->
                    val prevM = current.extensionMarkets
                    current.copy(
                        extensionMarkets = prevM.copy(
                            catalog = if (clearStaleCatalog) null else prevM.catalog,
                            catalogOwner = if (clearStaleCatalog) null else prevM.catalogOwner,
                            catalogLegacyAllowed = if (clearStaleCatalog) false else prevM.catalogLegacyAllowed,
                            marketOwnerEpoch = prevM.marketOwnerEpoch + 1L,
                            activeOperation = null,
                            activeOperationOwner = null,
                            activePreview = null,
                            previewConsentToken = 0L,
                            previewLegacyAllowed = false,
                            previewTargetMarket = null,
                            previewTargetId = null,
                            previewUpgradeOf = null,
                            previewTargetOwner = null,
                            feedback = SpatialMarketFeedback(
                                noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                isError = true,
                            ),
                        ),
                    )
                }
                dispatchOwner = null
                retryRequireLegacy = false
                seq = 0L
            } else {
                dispatchOwner = explicitOpOwner ?: if (activeOperationIsLegacy) null else currentDefault
                retryRequireLegacy = !isDemoLocked() &&
                    dispatchOwner == null &&
                    (activeOperationIsLegacy || !hasMultiManagerSignalsLocked())
                previewOpJob?.cancel()
                seq = ++previewOpSeq
                previewOpRequireLegacy = retryRequireLegacy
                activeOperationIsLegacy = retryRequireLegacy
                agreeOrRetryPostInFlightSeq = seq
                // R43-P2-2: Preserve the retry handoff while awaiting POST /retry so F's pre-return `Failed` push
                // never cancels this job!
                retryingSourceOpId = op.id
                retryingSourceOpSeq = seq
                retryingSourceSupersededOp = null
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            committingPreview = true,
                            feedback = SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.OperationRetried),
                        ),
                    )
                }
            }
        }
        if (seq == 0L) {
            if (reloadAfterOwnerlessRetryReject) {
                refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
            }
            return
        }
        val job = scope.launchTracked(Dispatchers.IO) {
            var reloadAfterConcreteCancel = false
            try {
                val res = runCatching {
                    withContext(requestManagerContext(dispatchOwner)) {
                        api.retryOperation(op.id)
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                val retried = res.getOrElse { failure ->
                    synchronized(hubStorageLock) {
                        val supersededPush = if (retryingSourceOpSeq == seq) {
                            val pushed = retryingSourceSupersededOp
                            retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
                            pushed
                        } else {
                            null
                        }
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                            previewOpJob = null
                            previewOpRequireLegacy = false
                            // R46-P2-6: If another client won the retry race (`409 not_retryable` / 404 / 410 or the
                            // server already pushed `Failed(retryable=false)`), withdraw retryability on `activeOperation`
                            // so Retry does not remain enabled indefinitely!
                            val notRetryableFailure = (failure as? HubFailure)?.let { hf ->
                                (hf.status == 409 && (hf.code.equals("not_retryable", ignoreCase = true) || hf.code.isNullOrBlank())) ||
                                    ((hf.status == 404 || hf.status == 410) && !isNoManagerError(hf))
                            } == true
                            state.update { current ->
                                val curOp = current.extensionMarkets.activeOperation
                                val nextOp = when {
                                    supersededPush != null && curOp?.id == supersededPush.id -> supersededPush
                                    notRetryableFailure && curOp?.id == op.id -> curOp.copy(retryable = false)
                                    else -> curOp
                                }
                                current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        activeOperation = nextOp,
                                        committingPreview = false,
                                        feedback = SpatialMarketFeedback(
                                            detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        }
                    }
                    return@launchTracked
                }
                val opOwner = SpatialAssistantGovernanceModel.normalizeManager(retried.manager) ?: dispatchOwner
                val stampedRetried = if (retried.manager.isNullOrBlank() && opOwner != null) {
                    retried.copy(manager = opOwner)
                } else {
                    retried
                }
                var retryLegacyOp = false
                var rejectLegacyRetryOnConcrete = false
                synchronized(hubStorageLock) {
                    if (agreeOrRetryPostInFlightSeq == seq) agreeOrRetryPostInFlightSeq = 0L
                    if (retryingSourceOpSeq == seq) {
                        retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
                    }
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) {
                        return@launchTracked
                    }
                    // R47-P2-3: If concrete manager B became observable while legacy POST /retry was on the wire,
                    // abandon the obsolete ownerless replacement instead of polling it without a selector against B!
                    if (retryRequireLegacy && opOwner == null &&
                        (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked())
                    ) {
                        previewOpJob = null
                        previewOpRequireLegacy = false
                        rejectLegacyRetryOnConcrete = true
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    catalog = null,
                                    catalogOwner = null,
                                    catalogLegacyAllowed = false,
                                    marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                    committingPreview = false,
                                    previewing = false,
                                    activeOperation = null,
                                    activeOperationOwner = null,
                                    activePreview = null,
                                    previewConsentToken = 0L,
                                    previewLegacyAllowed = false,
                                    previewTargetMarket = null,
                                    previewTargetId = null,
                                    previewUpgradeOf = null,
                                    previewTargetOwner = null,
                                    feedback = SpatialMarketFeedback(
                                        noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    } else {
                        retryLegacyOp = retryRequireLegacy && opOwner == null
                        previewOpRequireLegacy = retryLegacyOp
                        val (consistentRetriedPreview, retriedAuthPreviewId) = sanitizeNeedsConsentPreview(stampedRetried)
                        val sanitizedRetried = if (consistentRetriedPreview == null && stampedRetried.preview != null) {
                            stampedRetried.copy(preview = null)
                        } else {
                            stampedRetried
                        }
                        if (sanitizedRetried.state == ExtensionOperation.NeedsConsent) {
                            recordObservedConsentPreviewIdLocked(sanitizedRetried.id, retriedAuthPreviewId)
                        } else {
                            clearObservedConsentPreviewIdLocked()
                        }
                        // R44-P2-1: Adopt replacement operation N into `activeOperation` in the EXACT same critical
                        // section that clears `retryingSourceOpId`, so a delayed `Failed(F)` push fails `activeOp.id != F`
                        // even if N starts in `NeedsConsent` without a preview and suspends on `api.operation(N)`!
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    activeOperation = sanitizedRetried,
                                    activeOperationOwner = opOwner,
                                    activePreview = consistentRetriedPreview,
                                    previewConsentToken = nextPreviewConsentTokenLocked(current.extensionMarkets, consistentRetriedPreview),
                                    previewLegacyAllowed = consistentRetriedPreview != null && retryLegacyOp,
                                    previewing = sanitizedRetried.state == ExtensionOperation.NeedsConsent && consistentRetriedPreview == null,
                                    committingPreview = if (sanitizedRetried.state == ExtensionOperation.Running) false else current.extensionMarkets.committingPreview,
                                ),
                            )
                        }
                    }
                }
                if (rejectLegacyRetryOnConcrete) {
                    refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                    return@launchTracked
                }
                // R42-P2-5: Preview retry enters a cancellable pre-consent Running stage; clear committingPreview
                // so the Cancel button stays enabled while the retry download/verification runs!
                pollOperationUntilStop(
                    api = api,
                    initial = stampedRetried,
                    hubGen = hubGen,
                    connection = connection,
                    seq = seq,
                    isUpgrade = stampedRetried.kind == "upgrade",
                    targetOwner = opOwner,
                    cancellableWhileRunning = true,
                    legacyOrigin = retryLegacyOp,
                    expectedPreviewId = sanitizeNeedsConsentPreview(stampedRetried).second,
                )
            } finally {
                synchronized(hubStorageLock) {
                    if (agreeOrRetryPostInFlightSeq == seq) agreeOrRetryPostInFlightSeq = 0L
                    if (previewOpCanceledByConcreteSeq == seq) {
                        previewOpCanceledByConcreteSeq = 0L
                        reloadAfterConcreteCancel = currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                    if (retryingSourceOpSeq == seq) {
                        retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
                    }
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                        previewOpJob = null
                        previewOpRequireLegacy = false
                        if (state.value.extensionMarkets.committingPreview) {
                            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(committingPreview = false)) }
                        }
                    }
                }
                if (reloadAfterConcreteCancel) {
                    refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                if (job.isActive) previewOpJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun cancelActiveOperation(expectedHubGen: Long? = null) {
        val hubGen: Long
        val op: ExtensionOperation
        val cancelOwner: String?
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val connection: OkHttpHubConnection?
        val seq: Long
        val requireLegacyAtCancel: Boolean
        var rejectedOnConcreteCancel = false
        var shouldRefreshCatalogOnConcreteReject = false
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            val m = state.value.extensionMarkets
            if (m.cancelingOperation) return
            op = m.activeOperation ?: return
            cancelOwner = SpatialAssistantGovernanceModel.normalizeManager(m.activeOperationOwner)
                ?: SpatialAssistantGovernanceModel.normalizeManager(op.manager)
                ?: SpatialAssistantGovernanceModel.normalizeManager(m.previewTargetOwner)
            scope = activeScopeLocked() ?: defaultScope
            connection = activeLiveConnectionLocked()
            api = if (isDemoLocked()) null else activeApiLocked(hubGen)
            previewOpJob?.cancel(); previewOpJob = null; seq = ++previewOpSeq
            retryingSourceOpId = null; retryingSourceOpSeq = 0L; retryingSourceSupersededOp = null
            // Terminal failed operation (Close) or offline/demo: dismiss locally immediately!
            if (op.failed || !op.active || api == null) {
                previewOpRequireLegacy = false
                activeOperationIsLegacy = false
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            previewing = false,
                            committingPreview = false,
                            cancelingOperation = false,
                            activePreview = null,
                            previewConsentToken = 0L,
                            activeOperation = null,
                            activeOperationOwner = null,
                            previewTargetMarket = null,
                            previewTargetId = null,
                            previewUpgradeOf = null,
                            previewTargetOwner = null,
                            feedback = if (op.failed) null else SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.OperationCanceled),
                        ),
                    )
                }
                return
            }
            // R51-P1-1 / R52-P1-1: Capture immutable legacy provenance independently of sequence validity! ANY live
            // ownerless operation (`cancelOwner == null`) MUST reject immediately if concrete/multi-manager signals
            // exist, otherwise verify legacy support and atomically enqueue under `hubStorageLock`!
            val cancelLegacyOp = !isDemoLocked() && cancelOwner == null
            requireLegacyAtCancel = cancelLegacyOp
            if (cancelLegacyOp && (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked())) {
                previewOpRequireLegacy = false
                activeOperationIsLegacy = false
                val clearStaleCatalog = m.catalogLegacyAllowed || m.catalogOwner == null
                shouldRefreshCatalogOnConcreteReject = clearStaleCatalog && (m.catalog != null || m.activeTab == SpatialExtensionsTab.Market)
                state.update { current ->
                    val prevM = current.extensionMarkets
                    current.copy(
                        extensionMarkets = prevM.copy(
                            catalog = if (clearStaleCatalog) null else prevM.catalog,
                            catalogOwner = if (clearStaleCatalog) null else prevM.catalogOwner,
                            catalogLegacyAllowed = if (clearStaleCatalog) false else prevM.catalogLegacyAllowed,
                            marketOwnerEpoch = prevM.marketOwnerEpoch + 1L,
                            previewing = false,
                            committingPreview = false,
                            cancelingOperation = false,
                            activePreview = null,
                            previewConsentToken = 0L,
                            previewLegacyAllowed = false,
                            activeOperation = null,
                            activeOperationOwner = null,
                            previewTargetMarket = null,
                            previewTargetId = null,
                            previewUpgradeOf = null,
                            previewTargetOwner = null,
                            feedback = SpatialMarketFeedback(
                                noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                isError = true,
                            ),
                        ),
                    )
                }
                rejectedOnConcreteCancel = true
            } else {
                previewOpRequireLegacy = cancelLegacyOp
                // R42-P2-7: Never claim cancellation succeeded before the server confirms `cancelOperation`; Go rejects
                // post-consent cancel with `409 cannot_cancel` while installation continues!
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            cancelingOperation = true,
                            feedback = null,
                        ),
                    )
                }
            }
        }
        if (rejectedOnConcreteCancel) {
            if (shouldRefreshCatalogOnConcreteReject) {
                refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
            }
            return
        }
        val job = scope.launchTracked(Dispatchers.IO, start = CoroutineStart.LAZY) {
            var reloadAfterConcreteCancel = false
            var reloadOnConcreteOwner = false
            try {
                // R50-P2-1 / R51-P1-1 / R52-P1-1: Abort immediately if superseded before start, and NEVER derive
                // legacy provenance from sequence validity so an invalidated sequence can NEVER fall through to an
                // unpinned `api.cancelOperation` call!
                val stillActive = synchronized(hubStorageLock) {
                    currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq
                }
                if (!stillActive) return@launchTracked
                val requireLegacyCancel = requireLegacyAtCancel
                if (requireLegacyCancel) {
                    when (fetchConcreteDefaultManagerOutcome(hubGen, connection)) {
                        is ManagerDiscoveryOutcome.Resolved -> {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                    previewOpJob = null
                                    previewOpRequireLegacy = false
                                    activeOperationIsLegacy = false
                                    reloadOnConcreteOwner = true
                                    state.update { current ->
                                        current.copy(
                                            extensionMarkets = current.extensionMarkets.copy(
                                                catalog = null,
                                                catalogOwner = null,
                                                catalogLegacyAllowed = false,
                                                marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                                previewing = false,
                                                committingPreview = false,
                                                cancelingOperation = false,
                                                activePreview = null,
                                                previewConsentToken = 0L,
                                                previewLegacyAllowed = false,
                                                activeOperation = null,
                                                activeOperationOwner = null,
                                                previewTargetMarket = null,
                                                previewTargetId = null,
                                                previewUpgradeOf = null,
                                                previewTargetOwner = null,
                                                feedback = SpatialMarketFeedback(
                                                    noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                                    isError = true,
                                                ),
                                            ),
                                        )
                                    }
                                }
                            }
                            if (reloadOnConcreteOwner) {
                                refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                            }
                            return@launchTracked
                        }
                        ManagerDiscoveryOutcome.Unresolved -> {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                    previewOpJob = null
                                    previewOpRequireLegacy = false
                                    state.update { current ->
                                        current.copy(
                                            extensionMarkets = current.extensionMarkets.copy(
                                                cancelingOperation = false,
                                                feedback = SpatialMarketFeedback(
                                                    noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                                    isError = true,
                                                ),
                                            ),
                                        )
                                    }
                                }
                            }
                            return@launchTracked
                        }
                        ManagerDiscoveryOutcome.LegacyUnsupported -> Unit
                    }
                }
                val beforeLegacyCancelLocked: () -> Boolean = {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) {
                        false
                    } else if (requireLegacyCancel && (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null ||
                            hasMultiManagerSignalsLocked() ||
                            defaultManagerDiscovery?.isOwnershipInvalidatedLocked(hubGen) == true)
                    ) {
                        val hasConcrete = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked()
                        previewOpJob = null
                        previewOpRequireLegacy = false
                        if (hasConcrete) {
                            activeOperationIsLegacy = false
                            reloadOnConcreteOwner = true
                        }
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    catalog = if (hasConcrete) null else current.extensionMarkets.catalog,
                                    catalogOwner = if (hasConcrete) null else current.extensionMarkets.catalogOwner,
                                    catalogLegacyAllowed = if (hasConcrete) false else current.extensionMarkets.catalogLegacyAllowed,
                                    marketOwnerEpoch = if (hasConcrete) current.extensionMarkets.marketOwnerEpoch + 1L else current.extensionMarkets.marketOwnerEpoch,
                                    cancelingOperation = false,
                                    activePreview = if (hasConcrete) null else current.extensionMarkets.activePreview,
                                    previewConsentToken = if (hasConcrete) 0L else current.extensionMarkets.previewConsentToken,
                                    previewLegacyAllowed = if (hasConcrete) false else current.extensionMarkets.previewLegacyAllowed,
                                    activeOperation = if (hasConcrete) null else current.extensionMarkets.activeOperation,
                                    activeOperationOwner = if (hasConcrete) null else current.extensionMarkets.activeOperationOwner,
                                    previewTargetMarket = if (hasConcrete) null else current.extensionMarkets.previewTargetMarket,
                                    previewTargetId = if (hasConcrete) null else current.extensionMarkets.previewTargetId,
                                    previewUpgradeOf = if (hasConcrete) null else current.extensionMarkets.previewUpgradeOf,
                                    previewTargetOwner = if (hasConcrete) null else current.extensionMarkets.previewTargetOwner,
                                    feedback = SpatialMarketFeedback(
                                        noticeKind = if (hasConcrete) SpatialMarketNoticeKind.CatalogOwnerChanged else SpatialMarketNoticeKind.OwnerUnresolved,
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                        false
                    } else {
                        true
                    }
                }
                val res = runCatching {
                    if (requireLegacyCancel && apiProvider == null && connection != null) {
                        executeAtomicLegacyHttp(
                            hubGen = hubGen,
                            connection = connection,
                            spec = LegacyHttpSpec(
                                pathSegments = listOf("api", "v1", "extensions", "-", "operations", op.id),
                                method = "DELETE",
                            ),
                            beforeEnqueueLocked = beforeLegacyCancelLocked,
                        )
                        Unit
                    } else {
                        if (requireLegacyCancel) {
                            val allowed = synchronized(hubStorageLock) { beforeLegacyCancelLocked() }
                            if (!allowed) throw LegacyMarketDispatchAbortedException()
                            currentCoroutineContext().ensureActive()
                        }
                        withContext(requestManagerContext(cancelOwner)) {
                            api!!.cancelOperation(op.id)
                        }
                    }
                }
                val err = res.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is LegacyMarketDispatchAbortedException) {
                    if (reloadOnConcreteOwner) {
                        refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                    }
                    return@launchTracked
                }
                val canceledOnServer = res.isSuccess || (err is HubFailure && (err.status == 404 || err.status == 410) && !isNoManagerError(err))
                if (canceledOnServer) {
                    var shouldRefreshCatalog = false
                    var reconcileExtIds: List<String> = emptyList()
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                            previewOpJob = null
                            previewOpRequireLegacy = false
                            activeOperationIsLegacy = false
                            val m = state.value.extensionMarkets
                            // R45-P2-9: Include BOTH `op.extension` (new ID on rename_to upgrades!) AND `previewUpgradeOf`
                            // (currently selected old ID!) so neutral cancellation reloads renamed detail panes too!
                            reconcileExtIds = listOfNotNull(
                                op.extension.trim().takeIf(String::isNotEmpty),
                                m.previewUpgradeOf?.trim()?.takeIf(String::isNotEmpty),
                                m.previewTargetId?.trim()?.takeIf(String::isNotEmpty),
                            ).distinct()
                            val hadCatalogOrLoading = m.catalog != null || m.catalogLoading || catalogJob?.isActive == true
                            if (hadCatalogOrLoading) {
                                catalogJob?.cancel(); catalogJob = null; catalogRequireLegacy = false; catalogSeq++
                            }
                            shouldRefreshCatalog = hadCatalogOrLoading || m.activeTab == SpatialExtensionsTab.Market
                            // R43-P2-6 / R45-P2-8: Go's DELETE removes already-terminal (including Succeeded!) records
                            // with 204, and 404/410 is equally ambiguous. Use neutral dismissal, clear stale cached
                            // catalog immediately so old Install buttons cannot re-enable on reload failure, and reconcile!
                            state.update {
                                it.copy(
                                    extensionMarkets = it.extensionMarkets.copy(
                                        catalog = if (hadCatalogOrLoading) null else it.extensionMarkets.catalog,
                                        catalogLoading = if (shouldRefreshCatalog) true else it.extensionMarkets.catalogLoading,
                                        previewing = false,
                                        committingPreview = false,
                                        cancelingOperation = false,
                                        activePreview = null,
                                        previewConsentToken = 0L,
                                        previewLegacyAllowed = false,
                                        activeOperation = null,
                                        activeOperationOwner = null,
                                        previewTargetMarket = null,
                                        previewTargetId = null,
                                        previewUpgradeOf = null,
                                        previewTargetOwner = null,
                                        feedback = null,
                                    ),
                                )
                            }
                        } else {
                            return@launchTracked
                        }
                    }
                    // R44-P2-6 / R45-P2-9: Neutral cancellation (204/404/410) reloads matching extension detail ONLY
                    // (across both new and renamed-from IDs) without invoking `onExtensionInstalledOrUpdated`!
                    reconcileExtIds.forEach { extId -> onExtensionDetailNeedsReload?.invoke(hubGen, extId, cancelOwner) }
                    onExtensionsChanged(hubGen)
                    if (shouldRefreshCatalog) {
                        refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
                    }
                    return@launchTracked
                }
                val failure = err ?: IllegalStateException("cancel failed")
                var resumeOp: ExtensionOperation? = null
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) {
                        return@launchTracked
                    }
                    val missingManager = isNoManagerError(failure)
                    if (missingManager) {
                        // R43-P2-7: Confirmed `404 no_manager` proves the owning manager has been removed; allow
                        // explicit local abandonment on user Cancel (surfacing OwnerUnresolved error rather than
                        // OperationCanceled so the unknown remote outcome is preserved while unblocking manager B!).
                        previewOpJob = null
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    previewing = false,
                                    committingPreview = false,
                                    cancelingOperation = false,
                                    activePreview = null,
                                    previewConsentToken = 0L,
                                    previewLegacyAllowed = false,
                                    activeOperation = null,
                                    activeOperationOwner = null,
                                    previewTargetMarket = null,
                                    previewTargetId = null,
                                    previewUpgradeOf = null,
                                    previewTargetOwner = null,
                                    feedback = SpatialMarketFeedback(
                                        noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    } else {
                        val stillOp = state.value.extensionMarkets.activeOperation
                        val willPollFresh = stillOp != null && stillOp.active && stillOp.state == ExtensionOperation.NeedsConsent
                        // R44-P2-3: On `409 cannot_cancel` (another client already agreed!), immediately drop the
                        // obsolete consent preview so Confirm can NEVER re-submit it (even if recovery GET fails),
                        // and hold `previewing = true` during any fresh consent-recovery GET!
                        val cannotCancel = (failure as? HubFailure)?.status == 409
                        state.update { current ->
                            val curM = current.extensionMarkets
                            current.copy(
                                extensionMarkets = curM.copy(
                                    cancelingOperation = false,
                                    activePreview = if (cannotCancel) null else curM.activePreview,
                                    previewConsentToken = if (cannotCancel) 0L else curM.previewConsentToken,
                                    previewLegacyAllowed = if (cannotCancel) false else curM.previewLegacyAllowed,
                                    previewing = if (!cannotCancel && willPollFresh && curM.activePreview != null) true else curM.previewing,
                                    feedback = SpatialMarketFeedback(
                                        detail = SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                        // R42-P2-7 / R43-P2-5: Resume fresh polling even if local state still showed `NeedsConsent`,
                        // because another client may have already agreed (`409 cannot_cancel`) and moved it to Running!
                        if (stillOp != null && stillOp.active) {
                            resumeOp = stillOp
                        } else {
                            previewOpJob = null
                        }
                    }
                }
                resumeOp?.let { liveOp ->
                    var resumeExpectedPreviewId: String? = null
                    val stillValidToResume = synchronized(hubStorageLock) {
                        val valid = currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq
                        if (valid) {
                            resumeExpectedPreviewId = latestObservedConsentPreviewId?.takeIf { it.first == liveOp.id }?.second
                        }
                        valid
                    }
                    if (!stillValidToResume) return@launchTracked
                    pollOperationUntilStop(
                        api = api!!,
                        initial = liveOp,
                        hubGen = hubGen,
                        connection = connection,
                        seq = seq,
                        isUpgrade = liveOp.kind == "upgrade",
                        targetOwner = cancelOwner,
                        forceFreshPollFirst = liveOp.state == ExtensionOperation.NeedsConsent,
                        legacyOrigin = requireLegacyAtCancel,
                        expectedPreviewId = resumeExpectedPreviewId,
                    )
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (agreeOrRetryPostInFlightSeq == seq) agreeOrRetryPostInFlightSeq = 0L
                    if (previewOpCanceledByConcreteSeq == seq) {
                        previewOpCanceledByConcreteSeq = 0L
                        reloadAfterConcreteCancel = currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                        previewOpJob = null
                        previewOpRequireLegacy = false
                        if (state.value.extensionMarkets.cancelingOperation || state.value.extensionMarkets.previewing) {
                            state.update {
                                it.copy(
                                    extensionMarkets = it.extensionMarkets.copy(
                                        cancelingOperation = false,
                                        previewing = false,
                                    ),
                                )
                            }
                        }
                    }
                }
                if (reloadAfterConcreteCancel) {
                    refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                }
            }
        }
        var shouldStartCancel = false
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                previewOpJob = job
                shouldStartCancel = true
            } else {
                job.cancel()
            }
        }
        if (shouldStartCancel) job.start()
    }

    private fun requestManagerContext(owner: String?): CoroutineContext =
        owner?.takeIf(String::isNotBlank)?.let(::RequestManager) ?: EmptyCoroutineContext

    private sealed class ManagerDiscoveryOutcome {
        data class Resolved(val owner: String) : ManagerDiscoveryOutcome()
        data object LegacyUnsupported : ManagerDiscoveryOutcome()
        data object Unresolved : ManagerDiscoveryOutcome()
    }

    private fun hasMultiManagerSignalsLocked(): Boolean {
        val cur = state.value
        val hubGen = currentGenLocked()
        // R42-P2-1: Require POSITIVE multi-manager / concrete-manager evidence (`hasObservedConcreteManagerLocked`),
        // NEVER treating initial hello invalidation or legacy 404 null observations as multi-manager evidence!
        return cur.hubParity.extensions.any { !it.manager.isNullOrBlank() } ||
            cur.sessions.any { !it.manager.isNullOrBlank() } ||
            cur.machines.any { !it.manager.isNullOrBlank() } ||
            defaultManagerDiscovery?.hasObservedConcreteManagerLocked(hubGen) == true
    }

    /**
     * R39-P2-1 / R39-P2-2: Discovers the hub's concrete default manager from live `GET /api/v1/managers` whenever
     * Market flows run on a cold start before Governance or Models has queried `/managers`.
     */
    private suspend fun fetchConcreteDefaultManager(
        hubGen: Long,
        connection: OkHttpHubConnection?,
    ): String? = (fetchConcreteDefaultManagerOutcome(hubGen, connection) as? ManagerDiscoveryOutcome.Resolved)?.owner

    private suspend fun fetchConcreteDefaultManagerOutcome(
        hubGen: Long,
        connection: OkHttpHubConnection?,
    ): ManagerDiscoveryOutcome {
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
                return if (accepted) ManagerDiscoveryOutcome.Resolved(resolved) else ManagerDiscoveryOutcome.Unresolved
            }
            val multiMgr = synchronized(hubStorageLock) { hasMultiManagerSignalsLocked() }
            if (multiMgr) return ManagerDiscoveryOutcome.Unresolved
            val legacyAccepted = if (defaultManagerDiscovery != null && discoverySeq > 0L) {
                // R48-P1-1 / R49-P1-1: Record a confirmed legacy-null observation AND require `recordLocked` to accept
                // this sequence so a superseded discovery can NEVER authorize an unpinned legacy write!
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
            return if (legacyAccepted) ManagerDiscoveryOutcome.LegacyUnsupported else ManagerDiscoveryOutcome.Unresolved
        }
        var multiMgrAtStart = false
        val (baseUrl, token, discoverySeq) = synchronized(hubStorageLock) {
            multiMgrAtStart = hasMultiManagerSignalsLocked()
            if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || connection == null) {
                return if (multiMgrAtStart) ManagerDiscoveryOutcome.Unresolved else ManagerDiscoveryOutcome.LegacyUnsupported
            }
            // R40-P2-1: Always query the live connection's currently selected failover route endpoint first!
            Triple(
                connection.route.value?.endpoint?.url ?: activeHubUrlLocked(),
                activeTokenLocked(),
                defaultManagerDiscovery?.nextSeqLocked() ?: 0L,
            )
        }
        val root = baseUrl?.trimEnd('/')?.toHttpUrlOrNull() ?: return ManagerDiscoveryOutcome.Unresolved
        val bearer = token?.takeIf(String::isNotBlank) ?: return ManagerDiscoveryOutcome.Unresolved
        val url = root.newBuilder()
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("managers")
            .build()
        val req = Request.Builder()
            .url(url)
            .header("Authorization", "Bearer $bearer")
            .header("Accept", "application/json")
            .get()
            .build()
        var routeUnsupported = false
        val parsed = try {
            connection!!.http.client.newCall(req).execute().use { res ->
                if (!res.isSuccessful) {
                    if (res.code == 404 || res.code == 405 || res.code == 501) {
                        routeUnsupported = true
                    }
                    return@use null
                }
                val obj = JsonCodec.parseToJsonElement(res.body?.string().orEmpty()).jsonObject
                parseManagersDefaultAndSegments(obj)
            }
        } catch (ce: CancellationException) {
            throw ce
        } catch (_: Throwable) {
            null
        }
        if (parsed == null) {
            val multiNow = multiMgrAtStart || synchronized(hubStorageLock) { hasMultiManagerSignalsLocked() }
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
                return if (legacyAccepted) ManagerDiscoveryOutcome.LegacyUnsupported else ManagerDiscoveryOutcome.Unresolved
            }
            return ManagerDiscoveryOutcome.Unresolved
        }
        val (resolvedId, segmentsByManager) = parsed
        if (resolvedId != null && discoverySeq > 0L) {
            val accepted = synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection) {
                    val rec = defaultManagerDiscovery?.recordOrConfirmSameEpochLocked(hubGen, discoverySeq, resolvedId) ?: true
                    if (rec && segmentsByManager.isNotEmpty()) {
                        defaultManagerDiscovery?.recordManagerSegmentsLocked(hubGen, discoverySeq, segmentsByManager)
                    }
                    rec
                } else {
                    false
                }
            }
            if (!accepted) return ManagerDiscoveryOutcome.Unresolved
        }
        return if (resolvedId != null) {
            ManagerDiscoveryOutcome.Resolved(resolvedId)
        } else {
            ManagerDiscoveryOutcome.Unresolved
        }
    }

    private fun parseManagersDefaultAndSegments(obj: JsonObject): Pair<String?, Map<String, Boolean>>? {
        val hasTopDefault = obj.containsKey("default")
        val topDefault = if (hasTopDefault) {
            val defEl = obj["default"]
            if (defEl !is JsonPrimitive || !defEl.isString || defEl.content.isBlank()) return null
            defEl.content
        } else {
            null
        }
        val managersEl = obj["managers"]
        if (managersEl == null) return if (hasTopDefault) topDefault to emptyMap() else null
        val managersArr = managersEl as? JsonArray ?: return null
        val seenIds = HashSet<String>()
        val segmentsByManager = LinkedHashMap<String, Boolean>()
        var flaggedCount = 0
        var flaggedId: String? = null
        for (el in managersArr) {
            val mObj = el as? JsonObject ?: return null
            val id = (mObj["id"] as? JsonPrimitive)?.takeIf { it.isString }?.content?.takeIf(String::isNotBlank)
            if (id != null && !seenIds.add(id)) return null
            if (id != null) {
                (mObj["assistant_segments"] as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull?.let { seg ->
                    segmentsByManager[id] = seg
                }
            }
            val rowDefEl = mObj["default"]
            val isRowDefault = when (rowDefEl) {
                null -> false
                is JsonPrimitive -> if (rowDefEl.isString || rowDefEl.booleanOrNull == null) return null else rowDefEl.booleanOrNull == true
                else -> return null
            }
            if (topDefault == null && isRowDefault) {
                if (id == null) return null
                flaggedCount++
                if (flaggedCount > 1) return null
                flaggedId = id
            }
        }
        return when {
            topDefault != null -> topDefault to segmentsByManager
            flaggedCount == 1 -> flaggedId to segmentsByManager
            managersArr.isEmpty() -> null to segmentsByManager
            else -> null
        }
    }

    private fun resolveConcreteDefaultOwnerLocked(hubGen: Long, isDemo: Boolean): String? {
        val cur = state.value
        if (isDemo) {
            // R37-P2-7: Demo governance keeps extensionTrustManagerId=null; match it directly instead of literal "assistant".
            return SpatialAssistantGovernanceModel.normalizeManager(cur.assistantGovernance.extensionTrustManagerId)
        }
        // R37-P1-3: When default-manager discovery is actively tracked for this hubGen, trust its live value
        // (returning null while invalidated/unresolved rather than falling back to a stale extensionTrustManagerId!).
        if (cur.observedDefaultManagerGen == hubGen) {
            return SpatialAssistantGovernanceModel.normalizeManager(cur.observedDefaultManagerId)
        }
        return SpatialAssistantGovernanceModel.normalizeManager(
            cur.assistantGovernance.extensionTrustManagerId.takeIf { cur.assistantGovernance.extensionTrustOwnerChecked },
        )
    }

    /**
     * R37-P1-3 / R37-P2-7: Resolves `(concreteOwner, legacyOwnerAllowed)` for an extension installation.
     * In multi-manager hubs where no concrete owner can be determined, `legacyOwnerAllowed = false` blocks unpinned
     * destructive DELETE requests from silently routing to a different default manager.
     */
    private fun resolveExtensionOwnerLocked(
        hubGen: Long,
        extensionId: String,
        explicitOwner: String?,
        isDemo: Boolean,
        defaultManagerOnly: Boolean = false,
    ): Pair<String?, Boolean> {
        if (isDemo) {
            return resolveConcreteDefaultOwnerLocked(hubGen, isDemo = true) to true
        }
        SpatialAssistantGovernanceModel.normalizeManager(explicitOwner)?.let { return it to false }
        val cur = state.value
        val knownDefault = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
        val hasMultiManagerSignals = hasMultiManagerSignalsLocked()
        // R38-P1-1: Market catalog routes strictly belong to the hub's default manager (`ownership.go:83-98`,
        // `extension_market_catalog.go:235-244`). NEVER fall back to a non-default manager's parity entry (e.g. B/X
        // when default manager A failed its merged-list call)!
        if (defaultManagerOnly) {
            return if (knownDefault != null) {
                knownDefault to false
            } else {
                null to !hasMultiManagerSignals
            }
        }
        if (cur.extensions.selectedExtensionId == extensionId) {
            SpatialAssistantGovernanceModel.normalizeManager(cur.extensions.selectedExtensionManager)
                ?.let { return it to false }
            SpatialAssistantGovernanceModel.normalizeManager(cur.extensions.selectedDetail?.extension?.manager)
                ?.let { return it to false }
            // R46-P2-1: An open ownerless legacy detail MUST NOT adopt a newly arrived parity manager B!
            if (cur.extensions.selectedDetail != null) {
                return null to !hasMultiManagerSignals
            }
        }
        val matchingEntries = cur.hubParity.extensions.filter { it.id == extensionId }
        val explicitManagers = matchingEntries.mapNotNull {
            SpatialAssistantGovernanceModel.normalizeManager(it.manager)
        }.distinct()
        if (matchingEntries.size == 1 && explicitManagers.size == 1) {
            return explicitManagers.single() to false
        }
        if (knownDefault != null &&
            (matchingEntries.isEmpty() || matchingEntries.any { extensionMatchesOwner(it.manager, knownDefault, knownDefault) })
        ) {
            return knownDefault to false
        }
        return null to !hasMultiManagerSignals
    }

    private fun extensionMatchesOwner(
        extManager: String?,
        targetOwner: String?,
        currentDefaultOwner: String?,
    ): Boolean {
        val normExt = SpatialAssistantGovernanceModel.normalizeManager(extManager)
        if (targetOwner == null) {
            return normExt == null
        }
        return normExt == targetOwner || (normExt == null && (currentDefaultOwner == null || currentDefaultOwner == targetOwner))
    }

    private fun pruneRenamedAliasesForRemoved(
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

    private fun filterRemovedExtensionsForOwner(
        extensions: List<HubExtension>,
        removedIds: Set<String>,
        targetOwner: String?,
        currentDefaultOwner: String? = null,
    ): List<HubExtension> {
        if (removedIds.isEmpty()) return extensions
        return extensions.filterNot { ext ->
            ext.id in removedIds && extensionMatchesOwner(ext.manager, targetOwner, currentDefaultOwner)
        }
    }

    private fun notifyExtensionMutated(hubGen: Long, extensionId: String, targetOwner: String?) {
        val ownerCb = onExtensionMutatedForOwner
        if (ownerCb != null) {
            ownerCb(hubGen, extensionId, targetOwner)
        } else {
            onExtensionMutated(hubGen, extensionId)
        }
    }

    private fun notifyExtensionUninstalled(hubGen: Long, extensionId: String, targetOwner: String?) {
        val ownerCb = onExtensionUninstalledForOwner
        if (ownerCb != null) {
            ownerCb(hubGen, extensionId, targetOwner)
        } else {
            onExtensionUninstalled(hubGen, extensionId)
        }
    }

    /**
     * R48-P2-3 / R49-P2-2 / R50-P2-8: Unified expiry handler for all `api.operation(id)` GET paths inside
     * [pollOperationUntilStop] (reconnect forced poll, `NeedsConsent` preview fetch, and ordinary `Running` poll).
     * When the server returns HTTP 404/410 (and NOT `404 no_manager`), neutrally clears the expired operation card
     * and triggers detail/parity/catalog reconciliation. Returns true when handled.
     */
    private suspend fun handleExpiredOperationIfVanished(
        failure: Throwable?,
        currentOp: ExtensionOperation,
        opPollOwner: String?,
        hubGen: Long,
        connection: OkHttpHubConnection?,
        seq: Long,
    ): Boolean {
        val opVanished = (failure as? HubFailure)?.let { hf ->
            (hf.status == 404 || hf.status == 410) && !isNoManagerError(hf)
        } == true
        if (!opVanished) return false
        var shouldRefreshVanishedCatalog = false
        var reconcileExtIds: List<String> = emptyList()
        synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) {
                return true
            }
            previewOpJob = null
            previewOpRequireLegacy = false
            activeOperationIsLegacy = false
            clearObservedConsentPreviewIdLocked()
            val m = state.value.extensionMarkets
            reconcileExtIds = listOfNotNull(
                currentOp.extension.trim().takeIf(String::isNotEmpty),
                m.previewUpgradeOf?.trim()?.takeIf(String::isNotEmpty),
                m.previewTargetId?.trim()?.takeIf(String::isNotEmpty),
            ).distinct()
            val hadCatalogOrLoading = m.catalog != null || m.catalogLoading || catalogJob?.isActive == true
            if (hadCatalogOrLoading) {
                catalogJob?.cancel(); catalogJob = null; catalogRequireLegacy = false; catalogSeq++
            }
            shouldRefreshVanishedCatalog = hadCatalogOrLoading || m.activeTab == SpatialExtensionsTab.Market
            state.update { current ->
                current.copy(
                    extensionMarkets = current.extensionMarkets.copy(
                        catalog = if (hadCatalogOrLoading) null else current.extensionMarkets.catalog,
                        catalogLoading = if (shouldRefreshVanishedCatalog) true else current.extensionMarkets.catalogLoading,
                        previewing = false,
                        committingPreview = false,
                        cancelingOperation = false,
                        activePreview = null,
                        previewConsentToken = 0L,
                        previewLegacyAllowed = false,
                        activeOperation = null,
                        activeOperationOwner = null,
                        previewTargetMarket = null,
                        previewTargetId = null,
                        previewUpgradeOf = null,
                        previewTargetOwner = null,
                    ),
                )
            }
        }
        reconcileExtIds.forEach { extId -> onExtensionDetailNeedsReload?.invoke(hubGen, extId, opPollOwner) }
        onExtensionsChanged(hubGen)
        if (shouldRefreshVanishedCatalog) {
            refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
        }
        return true
    }

    private suspend fun pollOperationUntilStop(
        api: ExtensionManagement,
        initial: ExtensionOperation,
        hubGen: Long,
        connection: OkHttpHubConnection?,
        seq: Long,
        isUpgrade: Boolean,
        targetOwner: String? = null,
        cancellableWhileRunning: Boolean = false,
        forceFreshPollFirst: Boolean = false,
        legacyOrigin: Boolean = false,
        expectedPreviewId: String? = null,
    ) {
        var currentOp = initial
        var pendingFreshPoll = forceFreshPollFirst
        var polls = 0
        // R64-P2-1: Pin any established consent previewId across intermediate `Running` responses during recovery
        // so a transient `Running` response followed by stale `NeedsConsent(alpha/alpha)` can never clear `beta`!
        var pinnedExpectedPreviewId: String? = expectedPreviewId?.trim()?.takeIf(String::isNotEmpty)
        // R44-P2-4: Evaluate `currentOp` BEFORE checking `polls >= maxOpPolls` so the final GET response AND any
        // `NeedsConsent` `continue` transition are NEVER discarded on the poll boundary!
        while (true) {
            if (pendingFreshPoll) {
                pendingFreshPoll = false
                val opPollOwner = SpatialAssistantGovernanceModel.normalizeManager(currentOp.manager) ?: targetOwner
                val freshRes = runCatching {
                    withContext(requestManagerContext(opPollOwner)) {
                        api.operation(currentOp.id)
                    }
                }
                val freshErr = freshRes.exceptionOrNull()
                if (freshErr is CancellationException) throw freshErr
                val freshOp = freshRes.getOrNull()
                if (freshOp == null) {
                    if (handleExpiredOperationIfVanished(freshErr, currentOp, opPollOwner, hubGen, connection, seq)) {
                        return
                    }
                    // Keep the existing operation card and cancel error feedback intact on transient GET failure,
                    // while clearing BOTH `previewing` and `committingPreview` so Cancel re-enables immediately!
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                            previewOpJob = null
                            val curM = state.value.extensionMarkets
                            if (curM.previewing || curM.committingPreview) {
                                state.update {
                                    it.copy(
                                        extensionMarkets = it.extensionMarkets.copy(
                                            previewing = false,
                                            committingPreview = false,
                                        ),
                                    )
                                }
                            }
                        }
                    }
                    return
                }
                currentOp = freshOp
            }
            if (currentOp.state == ExtensionOperation.NeedsConsent) {
                val opPollOwner = SpatialAssistantGovernanceModel.normalizeManager(currentOp.manager) ?: targetOwner
                val (initialConsistentPreview, initialAuthPreviewId) = sanitizeNeedsConsentPreview(currentOp)
                // R62-P2-1 / R63-P2-1 / R64-P2-1: Prioritize any preserved recovery previewId over the incoming
                // response, record the authoritative observed consent previewId BEFORE issuing any supplemental GET,
                // and pin it across any intermediate `Running` responses!
                val observedBeforeSupplemental = pinnedExpectedPreviewId ?: initialAuthPreviewId
                val effectiveRequiredBeforeSupplemental = synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) {
                        return
                    }
                    val existingObserved = latestObservedConsentPreviewId?.takeIf { it.first == currentOp.id }?.second
                    if (existingObserved == null && observedBeforeSupplemental != null) {
                        recordObservedConsentPreviewIdLocked(currentOp.id, observedBeforeSupplemental)
                    }
                    existingObserved ?: observedBeforeSupplemental
                }
                if (effectiveRequiredBeforeSupplemental != null) {
                    pinnedExpectedPreviewId = effectiveRequiredBeforeSupplemental
                }
                val initialMatchesExpected = initialConsistentPreview != null && (
                    effectiveRequiredBeforeSupplemental == null ||
                        initialConsistentPreview.previewId.trim() == effectiveRequiredBeforeSupplemental
                    )
                val withPreview = if (initialMatchesExpected) {
                    currentOp
                } else {
                    val opRes = runCatching {
                        withContext(requestManagerContext(opPollOwner)) {
                            api.operation(currentOp.id)
                        }
                    }
                    val opErr = opRes.exceptionOrNull()
                    if (opErr is CancellationException) throw opErr
                    opRes.getOrElse { failure ->
                        if (handleExpiredOperationIfVanished(failure, currentOp, opPollOwner, hubGen, connection, seq)) {
                            return
                        }
                        val missingManager = isNoManagerError(failure)
                        val safeFailedOp = if (initialConsistentPreview != null) {
                            currentOp
                        } else {
                            currentOp.copy(
                                preview = null,
                                previewId = initialAuthPreviewId ?: currentOp.previewId,
                            )
                        }
                        synchronized(hubStorageLock) {
                            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                                previewOpJob = null
                                previewOpRequireLegacy = false
                                state.update { current ->
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            previewing = false,
                                            committingPreview = false,
                                            activeOperation = if (safeFailedOp.manager.isNullOrBlank() && opPollOwner != null) {
                                                safeFailedOp.copy(manager = opPollOwner)
                                            } else {
                                                safeFailedOp
                                            },
                                            activeOperationOwner = opPollOwner,
                                            activePreview = null,
                                            previewConsentToken = 0L,
                                            previewLegacyAllowed = false,
                                            feedback = SpatialMarketFeedback(
                                                noticeKind = if (missingManager) SpatialMarketNoticeKind.OwnerUnresolved else null,
                                                detail = if (missingManager) null else SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                                isError = true,
                                            ),
                                        ),
                                    )
                                }
                            }
                        }
                        return
                    }
                }
                if (withPreview.state != ExtensionOperation.NeedsConsent) {
                    currentOp = withPreview
                    continue
                }
                var reloadLegacyConsentConflict = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) return
                    previewOpJob = null
                    previewOpRequireLegacy = false
                    val resolvedConsentOwner = SpatialAssistantGovernanceModel.normalizeManager(withPreview.manager) ?: opPollOwner
                    // R45-P2-2: If an ownerless legacy consent recovery finished AFTER a concrete manager became
                    // observable, reject the obsolete legacy preview with CatalogOwnerChanged instead of publishing
                    // it with `previewLegacyAllowed = false` where Confirm would rebind to the new manager!
                    if (resolvedConsentOwner == null &&
                        (legacyOrigin || state.value.extensionMarkets.previewTargetOwner == null) &&
                        (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked())
                    ) {
                        reloadLegacyConsentConflict = true
                        clearObservedConsentPreviewIdLocked()
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    catalog = null,
                                    catalogOwner = null,
                                    catalogLegacyAllowed = false,
                                    marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                    previewing = false,
                                    committingPreview = false,
                                    cancelingOperation = false,
                                    activePreview = null,
                                    previewConsentToken = 0L,
                                    previewLegacyAllowed = false,
                                    activeOperation = null,
                                    activeOperationOwner = null,
                                    previewTargetMarket = null,
                                    previewTargetId = null,
                                    previewUpgradeOf = null,
                                    previewTargetOwner = null,
                                    feedback = SpatialMarketFeedback(
                                        noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    } else {
                        val stampedOp = if (withPreview.manager.isNullOrBlank() && resolvedConsentOwner != null) {
                            withPreview.copy(manager = resolvedConsentOwner)
                        } else {
                            withPreview
                        }
                        // R61-P2-1: Validate BOTH internal consistency (op.previewId vs preview.previewId) AND match
                        // against the latest observed consent identity before publishing any recovered preview!
                        val (consistentRespPreview, respAuthPreviewId) = sanitizeNeedsConsentPreview(stampedOp)
                        val requiredPreviewId = latestObservedConsentPreviewId
                            ?.takeIf { it.first == stampedOp.id }
                            ?.second
                            ?: pinnedExpectedPreviewId
                            ?: initialAuthPreviewId
                        val respOpId = stampedOp.previewId?.trim()?.takeIf(String::isNotEmpty)
                        val respNestedId = consistentRespPreview?.previewId?.trim()?.takeIf(String::isNotEmpty)
                        val recoveredPreviewValid = consistentRespPreview != null && (
                            requiredPreviewId == null || (
                                respNestedId == requiredPreviewId &&
                                    (respOpId == null || respOpId == requiredPreviewId)
                                )
                            )
                        val effectivePublishedPreview = if (recoveredPreviewValid) consistentRespPreview else null
                        if (effectivePublishedPreview != null) {
                            recordObservedConsentPreviewIdLocked(stampedOp.id, respAuthPreviewId ?: effectivePublishedPreview.previewId)
                        } else if (requiredPreviewId != null) {
                            recordObservedConsentPreviewIdLocked(stampedOp.id, requiredPreviewId)
                        } else if (respAuthPreviewId != null) {
                            // R62-P2: Record authoritative `op.previewId` learned from an inconsistent/previewless
                            // recovery GET so a subsequent ID-less WS push + stale GET can NEVER publish an older preview!
                            recordObservedConsentPreviewIdLocked(stampedOp.id, respAuthPreviewId)
                        }
                        val effectivePublishedOp = if (effectivePublishedPreview != null) {
                            stampedOp
                        } else {
                            stampedOp.copy(
                                preview = null,
                                previewId = requiredPreviewId ?: stampedOp.previewId,
                            )
                        }
                        state.update {
                            val isLegacyPreview = resolvedConsentOwner == null &&
                                it.extensionMarkets.previewTargetOwner == null &&
                                (legacyOrigin || it.extensionMarkets.previewLegacyAllowed || it.extensionMarkets.catalogLegacyAllowed)
                            it.copy(
                                extensionMarkets = it.extensionMarkets.copy(
                                    previewing = false,
                                    committingPreview = false,
                                    cancelingOperation = false,
                                    activeOperation = effectivePublishedOp,
                                    activeOperationOwner = resolvedConsentOwner,
                                    activePreview = effectivePublishedPreview,
                                    previewConsentToken = nextPreviewConsentTokenLocked(it.extensionMarkets, effectivePublishedPreview),
                                    previewLegacyAllowed = effectivePublishedPreview != null && isLegacyPreview,
                                ),
                            )
                        }
                    }
                }
                if (reloadLegacyConsentConflict) {
                    refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                }
                return
            }
            if (currentOp.state == ExtensionOperation.Succeeded) {
                var completionAction: SucceededCompletionAction? = null
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) return
                    previewOpJob = null
                    previewOpRequireLegacy = false
                    completionAction = completeOperationSucceededLocked(
                        op = currentOp,
                        hubGen = hubGen,
                        fallbackOwner = targetOwner,
                        isUpgrade = isUpgrade,
                    )
                }
                completionAction?.let { finishOperationSucceededPostLock(hubGen, it) }
                return
            }
            if (currentOp.state == ExtensionOperation.Failed || currentOp.state == ExtensionOperation.Canceled) {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) return
                    previewOpJob = null
                    previewOpRequireLegacy = false
                    clearObservedConsentPreviewIdLocked()
                    val resolvedOpOwner = SpatialAssistantGovernanceModel.normalizeManager(currentOp.manager) ?: targetOwner
                    activeOperationIsLegacy = currentOp.state == ExtensionOperation.Failed &&
                        resolvedOpOwner == null &&
                        (legacyOrigin || activeOperationIsLegacy)
                    val stampedOp = if (currentOp.manager.isNullOrBlank() && resolvedOpOwner != null) {
                        currentOp.copy(manager = resolvedOpOwner)
                    } else {
                        currentOp
                    }
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                previewing = false,
                                committingPreview = false,
                                cancelingOperation = false,
                                activePreview = null,
                                previewConsentToken = 0L,
                                previewLegacyAllowed = false,
                                activeOperation = if (currentOp.state == ExtensionOperation.Failed) stampedOp else null,
                                activeOperationOwner = if (currentOp.state == ExtensionOperation.Failed) resolvedOpOwner else null,
                                feedback = SpatialMarketFeedback(
                                    noticeKind = if (currentOp.state == ExtensionOperation.Canceled) SpatialMarketNoticeKind.OperationCanceled else null,
                                    detail = currentOp.error?.let { ShareRedact.stripHubCredentialsInText(it) },
                                    isError = currentOp.state == ExtensionOperation.Failed,
                                ),
                            ),
                        )
                    }
                }
                return
            }

            // Still running: publish step progress (replacing any prior preview card) and poll again.
            val runningOwner = SpatialAssistantGovernanceModel.normalizeManager(currentOp.manager) ?: targetOwner
            val stampedRunning = if (currentOp.manager.isNullOrBlank() && runningOwner != null) {
                currentOp.copy(manager = runningOwner)
            } else {
                currentOp
            }
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq) return
                // R64-P2-1: Preserve any pinned consent previewId across intermediate `Running` poll responses
                // during recovery so a subsequent stale `NeedsConsent(alpha/alpha)` cannot resurrect obsolete consent!
                if (pinnedExpectedPreviewId == null) {
                    clearObservedConsentPreviewIdLocked()
                }
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            committingPreview = if (cancellableWhileRunning) false else it.extensionMarkets.committingPreview,
                            activeOperation = stampedRunning,
                            activeOperationOwner = runningOwner,
                            activePreview = null,
                            previewConsentToken = 0L,
                            previewLegacyAllowed = false,
                        ),
                    )
                }
            }
            if (polls >= maxOpPolls) break
            polls++
            if (pollIntervalMs > 0L) delay(pollIntervalMs)
            val opPollOwner = SpatialAssistantGovernanceModel.normalizeManager(currentOp.manager) ?: targetOwner
            val nextRes = runCatching {
                withContext(requestManagerContext(opPollOwner)) {
                    api.operation(currentOp.id)
                }
            }
            val err = nextRes.exceptionOrNull()
            if (err is CancellationException) throw err
            currentOp = nextRes.getOrElse { failure ->
                if (handleExpiredOperationIfVanished(failure, currentOp, opPollOwner, hubGen, connection, seq)) {
                    return
                }
                val missingManager = isNoManagerError(failure)
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                        previewOpJob = null
                        previewOpRequireLegacy = false
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    previewing = false,
                                    committingPreview = false,
                                    feedback = SpatialMarketFeedback(
                                        noticeKind = if (missingManager) SpatialMarketNoticeKind.OwnerUnresolved else null,
                                        detail = if (missingManager) null else SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                    }
                }
                return
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && previewOpSeq == seq) {
                previewOpJob = null
                previewOpRequireLegacy = false
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            previewing = false,
                            committingPreview = false,
                            cancelingOperation = false,
                            activePreview = null,
                            previewConsentToken = 0L,
                            previewLegacyAllowed = false,
                        ),
                    )
                }
            }
        }
    }

    // ---- Safe Market Extension Uninstall (2-Step, keepData, pack members, 409 cascade & partial_uninstall) ----

    fun openUninstallPrompt(
        extensionId: String,
        extensionName: String,
        isPack: Boolean? = null,
        expectedHubGen: Long? = null,
        targetOwner: String? = null,
        defaultManagerOnly: Boolean = false,
        expectedOwnerEpoch: Long? = null,
    ) {
        val cleanId = extensionId.trim()
        if (cleanId.isEmpty()) return
        val hubGen: Long
        val probeSeq: Long
        val connection: OkHttpHubConnection?
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val needsRemotePackProbe: Boolean
        val needsRemoteOwnerDiscovery: Boolean
        val capturedOwner: String?
        val probeStartObsSeq: Long
        val probeStartNonUninstallEpoch: Long
        val hadMatchingDetailAtProbeStart: Boolean
        var shouldRefreshStaleCatalog = false
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isBusyWithInstallOrUninstallLocked()) return
            uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null
            probeSeq = ++uninstallPackProbeSeq
            probeStartNonUninstallEpoch = nonUninstallCompletionEpochSeq
            val isDemo = isDemoLocked()
            connection = activeLiveConnectionLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            // R39-P1-3 / R40-P1-1 / R41-P1-2: Reject stale Market row uninstall callbacks whether the catalog is
            // still cached under A OR was already cleared by roster invalidation (`staleEpoch` / `staleExplicitOwner`)!
            if (defaultManagerOnly && !isDemo) {
                val cachedCatalog = state.value.extensionMarkets.catalog
                val cachedCatalogOwner = SpatialAssistantGovernanceModel.normalizeManager(state.value.extensionMarkets.catalogOwner)
                val currentDefault = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                val normTargetOwner = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
                val staleEpoch = expectedOwnerEpoch != null && expectedOwnerEpoch != state.value.extensionMarkets.marketOwnerEpoch
                val staleExplicitOwner = normTargetOwner != null && (
                    cachedCatalog == null ||
                        (cachedCatalogOwner != null && cachedCatalogOwner != normTargetOwner) ||
                        (currentDefault != null && currentDefault != normTargetOwner) ||
                        (cachedCatalogOwner == null && currentDefault == null)
                    )
                val staleCachedCatalog = cachedCatalog != null && (
                    (cachedCatalogOwner != null && cachedCatalogOwner != currentDefault) ||
                        (cachedCatalogOwner == null && (currentDefault != null || hasMultiManagerSignalsLocked()))
                    )
                if (staleEpoch || staleExplicitOwner || staleCachedCatalog) {
                    shouldRefreshStaleCatalog = true
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                catalog = null,
                                catalogOwner = null,
                                catalogLegacyAllowed = false,
                                marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                uninstallPrompt = null,
                                feedback = SpatialMarketFeedback(
                                    noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
            }
            var rejectedOwnerlessDetail = false
            // R46-P2-1 / R48-P2-1: Reject detail-originated Uninstall when EITHER its captured `expectedOwnerEpoch` is
            // already stale OR an open ownerless legacy detail encounters a concrete manager or multi-manager signal!
            if (!defaultManagerOnly && !isDemo) {
                val normDetailTargetOwner = SpatialAssistantGovernanceModel.normalizeManager(targetOwner)
                val staleDetailEpoch = normDetailTargetOwner == null &&
                    expectedOwnerEpoch != null &&
                    expectedOwnerEpoch != state.value.extensionMarkets.marketOwnerEpoch
                val selExtNow = state.value.extensions
                val selOwnerNow = SpatialAssistantGovernanceModel.normalizeManager(
                    selExtNow.selectedDetail?.extension?.manager ?: selExtNow.selectedExtensionManager,
                )
                val openOwnerlessMatches = selExtNow.selectedExtensionId == cleanId &&
                    selExtNow.selectedDetail != null &&
                    selOwnerNow == null
                val ownerlessDetailClosed = normDetailTargetOwner == null &&
                    expectedOwnerEpoch != null &&
                    !openOwnerlessMatches
                val ownerlessDetailInvalidated = normDetailTargetOwner == null &&
                    invalidateOwnerlessSelectedDetailIfConcreteLocked(hubGen, cleanId)
                if (staleDetailEpoch || ownerlessDetailClosed || ownerlessDetailInvalidated) {
                    rejectedOwnerlessDetail = true
                    val curM = state.value.extensionMarkets
                    val clearStaleCatalog = curM.catalogLegacyAllowed || curM.catalogOwner == null
                    shouldRefreshStaleCatalog = clearStaleCatalog && (curM.catalog != null || curM.activeTab == SpatialExtensionsTab.Market)
                    state.update { current ->
                        val prevM = current.extensionMarkets
                        current.copy(
                            extensionMarkets = prevM.copy(
                                catalog = if (clearStaleCatalog) null else prevM.catalog,
                                catalogOwner = if (clearStaleCatalog) null else prevM.catalogOwner,
                                catalogLegacyAllowed = if (clearStaleCatalog) false else prevM.catalogLegacyAllowed,
                                marketOwnerEpoch = prevM.marketOwnerEpoch + 1L,
                                uninstallPrompt = null,
                                feedback = SpatialMarketFeedback(
                                    noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                    isError = true,
                                ),
                            ),
                        )
                    }
                }
            }
            if (shouldRefreshStaleCatalog || rejectedOwnerlessDetail) {
                needsRemotePackProbe = false
                needsRemoteOwnerDiscovery = false
                capturedOwner = null
                probeStartObsSeq = 0L
                hadMatchingDetailAtProbeStart = false
            } else {
                val (resolvedOwner, legacyAllowed) = resolveExtensionOwnerLocked(
                    hubGen = hubGen,
                    extensionId = cleanId,
                    explicitOwner = targetOwner,
                    isDemo = isDemo,
                    defaultManagerOnly = defaultManagerOnly,
                )
                capturedOwner = resolvedOwner
                probeStartObsSeq = nextPositiveObsSeqLocked(hubGen)
                hadMatchingDetailAtProbeStart = isMatchingDetailLoadedLocked(capturedOwner, cleanId)
                val selectedOwnerMatches = SpatialAssistantGovernanceModel.normalizeManager(
                    state.value.extensions.selectedDetail?.extension?.manager ?: state.value.extensions.selectedExtensionManager,
                ).let { selOwner -> capturedOwner == null || selOwner == null || selOwner == capturedOwner }
                val knownPack = isPack ?: when {
                    selectedOwnerMatches && state.value.extensions.selectedExtensionId == cleanId && state.value.extensions.selectedDetail != null ->
                        state.value.extensions.selectedDetail!!.extensionPack.isNotEmpty()
                    isDemo -> SpatialExtensionsModel.demoDetail(cleanId).extensionPack.isNotEmpty()
                    api == null -> false
                    else -> null
                }
                // R39-P2-1: On a healthy cold start before discovery has run, resolve default manager asynchronously
                // while holding `resolvingPack = true` so Market uninstall works without visiting Governance/Models!
                needsRemoteOwnerDiscovery = !isDemo &&
                    defaultManagerOnly &&
                    capturedOwner == null &&
                    !legacyAllowed &&
                    api != null &&
                    (connection != null || discoverDefaultManagerOverrideForTest != null)
                if (!isDemo && capturedOwner == null && !legacyAllowed && !needsRemoteOwnerDiscovery) {
                    // R41-P2-5: Refuse unresolved non-legacy uninstall immediately with a visible OwnerUnresolved
                    // notice rather than creating a hidden prompt that UI filters out silently!
                    needsRemotePackProbe = false
                    state.update { current ->
                        current.copy(
                            extensionMarkets = current.extensionMarkets.copy(
                                uninstallPrompt = null,
                                feedback = SpatialMarketFeedback(
                                    noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                    isError = true,
                                ),
                            ),
                        )
                    }
                } else {
                    needsRemotePackProbe = knownPack == null && api != null && (capturedOwner != null || legacyAllowed || needsRemoteOwnerDiscovery)
                    // R54-P2-3 / R55-P2-2 / R56-P1-4: Capture ALL owner-scoped rename/market destinations from
                    // cached catalog, parity listing, AND matching selected detail `upgrade.renameTo`/`marketId` so
                    // even partial listings without a cached catalog still invalidate uninstall consent on rename!
                    val currentDefaultForDest = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                    val effectiveOwnerForDest = capturedOwner ?: if (defaultManagerOnly) currentDefaultForDest else null
                    val catalogDests = if (catalogMatchesOwnerLocked(
                            owner = effectiveOwnerForDest,
                            currentDefaultOwner = currentDefaultForDest,
                            allowDefaultFallback = defaultManagerOnly,
                        )
                    ) {
                        state.value.extensionMarkets.catalog?.extensions
                            ?.filter { it.renameFrom?.trim() == cleanId }
                            ?.mapNotNull { it.id.trim().takeIf { id -> id.isNotEmpty() && id != cleanId } }
                            .orEmpty()
                    } else {
                        emptyList()
                    }
                    val parityDests = state.value.hubParity.extensions
                        .filter {
                            it.id == cleanId && extensionMatchesOwner(it.manager, effectiveOwnerForDest, currentDefaultForDest)
                        }
                        .flatMap { row ->
                            listOfNotNull(
                                row.upgrade?.renameTo?.trim()?.takeIf { id -> id.isNotEmpty() && id != cleanId },
                                row.upgrade?.marketId?.trim()?.takeIf { id -> id.isNotEmpty() && id != cleanId },
                            )
                        }
                    val detailDests = selectedDetailUpgradeDestinationsLocked(
                        extensionId = cleanId,
                        owner = effectiveOwnerForDest,
                        currentDefaultOwner = currentDefaultForDest,
                        allowDefaultFallback = defaultManagerOnly,
                    )
                    val capturedKnownDests = (catalogDests + parityDests + detailDests).toSet()
                    val capturedCatalogDest = catalogDests.firstOrNull()
                        ?: parityDests.firstOrNull()
                        ?: detailDests.firstOrNull()
                    // R59-P1-1: Capture declared pack members & current owner-installed member snapshot at prompt open
                    // so pack removal consent with `includeMembers=true` invalidates if new members are installed!
                    val initialDeclaredPackIds = when {
                        selectedOwnerMatches && state.value.extensions.selectedExtensionId == cleanId && state.value.extensions.selectedDetail != null ->
                            state.value.extensions.selectedDetail!!.extensionPack.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet()
                        isDemo ->
                            SpatialExtensionsModel.demoDetail(cleanId).extensionPack.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }.toSet()
                        else -> emptySet()
                    }
                    val baselineOwnerInstalled = ownerInstalledExtensionIdsLocked(effectiveOwnerForDest, currentDefaultForDest)
                    val initialInstalledPackMembers = if (initialDeclaredPackIds.isNotEmpty()) {
                        baselineOwnerInstalled.intersect(initialDeclaredPackIds)
                    } else {
                        emptySet()
                    }
                    val initialCanonical = when {
                        selectedOwnerMatches && state.value.extensions.selectedExtensionId == cleanId && state.value.extensions.selectedDetail != null ->
                            state.value.extensions.selectedDetail!!.extension.id.trim().ifBlank { cleanId }
                        else -> establishedAliasesForExtensionLocked(
                            extensionId = cleanId,
                            owner = effectiveOwnerForDest,
                            currentDefaultOwner = currentDefaultForDest,
                            allowDefaultFallback = defaultManagerOnly,
                        ).firstOrNull() ?: cleanId
                    }
                    val promptTok = ++uninstallPromptSeq
                    state.update {
                        it.copy(
                            extensionMarkets = it.extensionMarkets.copy(
                                uninstallPrompt = SpatialUninstallPrompt(
                                    extensionId = cleanId,
                                    extensionName = extensionName.ifBlank { cleanId },
                                    targetOwner = capturedOwner,
                                    legacyOwnerAllowed = legacyAllowed,
                                    fromMarketCatalog = defaultManagerOnly,
                                    openedFromDetail = !defaultManagerOnly && (
                                        state.value.extensions.selectedExtensionId != null ||
                                            state.value.extensions.selectedDetail != null
                                        ),
                                    isPack = knownPack == true,
                                    resolvingPack = needsRemotePackProbe || needsRemoteOwnerDiscovery,
                                    keepData = true,
                                    includeMembers = false,
                                    catalogDestinationId = capturedCatalogDest,
                                    knownDestinationIds = capturedKnownDests,
                                    declaredPackMemberIds = initialDeclaredPackIds,
                                    installedPackMemberIds = initialInstalledPackMembers,
                                    baselineOwnerInstalledIds = baselineOwnerInstalled,
                                    initialCanonicalId = initialCanonical,
                                    probedCanonicalObsSeq = if (initialCanonical != cleanId) nextPositiveObsSeqLocked(hubGen) else 0L,
                                    promptToken = promptTok,
                                ),
                                partialUninstall = null,
                                feedback = null,
                            ),
                        )
                    }
                }
            }
        }
        if (shouldRefreshStaleCatalog) {
            refreshCatalog(forceRefresh = true, expectedHubGen = expectedHubGen)
            return
        }
        if ((!needsRemotePackProbe && !needsRemoteOwnerDiscovery) || api == null) return
        val job = scope.launchTracked(Dispatchers.IO) {
            try {
                val effectiveOwner = capturedOwner ?: if (needsRemoteOwnerDiscovery) {
                    fetchConcreteDefaultManager(hubGen, connection)
                } else {
                    null
                }
                var packProbeError: Throwable? = null
                var probedDetail: ExtensionDetail? = null
                var actualProbeStartObsSeq = probeStartObsSeq
                var hadDetailAtActualGetStart = hadMatchingDetailAtProbeStart
                val resolvedPack = if (needsRemotePackProbe && (effectiveOwner != null || capturedOwner != null || !needsRemoteOwnerDiscovery)) {
                    // R54-P2-4: Allocate observation sequence immediately BEFORE `api.extension(cleanId)` (AFTER any
                    // async owner discovery!) so a listing that started and finished before this GET actually ran
                    // cannot falsely supersede this GET's genuine 404!
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || uninstallPackProbeSeq != probeSeq) {
                            return@launchTracked
                        }
                        actualProbeStartObsSeq = nextPositiveObsSeqLocked(hubGen)
                        hadDetailAtActualGetStart = isMatchingDetailLoadedLocked(effectiveOwner ?: capturedOwner, cleanId)
                    }
                    val res = runCatching {
                        withContext(requestManagerContext(effectiveOwner)) {
                            api.extension(cleanId)
                        }
                    }
                    val err = res.exceptionOrNull()
                    if (err is CancellationException) throw err
                    packProbeError = err
                    probedDetail = res.getOrNull()
                    probedDetail?.extensionPack?.isNotEmpty() == true
                } else {
                    null
                }
                val packProbeMissingManager = packProbeError?.let { isNoManagerError(it) } == true
                val packProbeNotFound = !packProbeMissingManager && (packProbeError as? HubFailure)?.let { hf ->
                    hf.status == 404 || hf.status == 410
                } == true
                var shouldRefreshMissingCatalog = false
                var supersededByNewerInstall = false
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || uninstallPackProbeSeq != probeSeq) {
                        return@launchTracked
                    }
                    uninstallPackProbeJob = null
                    val curPrompt = state.value.extensionMarkets.uninstallPrompt
                    if (curPrompt == null || curPrompt.extensionId != cleanId) {
                        return@launchTracked
                    }
                    // R50-P2-6 / R51-P1-3 / R54-P2-4: If the owner-scoped pack probe returns HTTP 404/410 (not `no_manager`),
                    // verify no newer positive installation observation (started AFTER this GET's actual dispatch seq!)
                    // superseded this probe before evicting parity/detail/trust!
                    if (packProbeNotFound || packProbeMissingManager) {
                        val resolvedOwnerForMissing = effectiveOwner ?: curPrompt.targetOwner
                        supersededByNewerInstall = packProbeNotFound && (
                            hasNewerPositiveObservationLocked(resolvedOwnerForMissing, cleanId, actualProbeStartObsSeq) ||
                                (!hadDetailAtActualGetStart && isMatchingDetailLoadedLocked(resolvedOwnerForMissing, cleanId))
                            )
                        if (supersededByNewerInstall) {
                            state.update { current ->
                                current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        uninstallPrompt = null,
                                    ),
                                )
                            }
                        } else {
                            val currentDefault = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                            val m = state.value.extensionMarkets
                            val catalogOwnerNorm = SpatialAssistantGovernanceModel.normalizeManager(m.catalogOwner)
                            val catalogWasInFlight = m.catalogLoading || catalogJob?.isActive == true
                            val affectsCatalog = packProbeNotFound && (
                                resolvedOwnerForMissing == null ||
                                    catalogOwnerNorm == null ||
                                    catalogOwnerNorm == resolvedOwnerForMissing ||
                                    catalogWasInFlight
                                )
                            val hadCatalogOrLoading = m.catalog != null || catalogWasInFlight
                            if (affectsCatalog && hadCatalogOrLoading) {
                                catalogJob?.cancel(); catalogJob = null; catalogRequireLegacy = false; catalogSeq++
                            }
                            shouldRefreshMissingCatalog = affectsCatalog && (hadCatalogOrLoading || m.activeTab == SpatialExtensionsTab.Market)
                            if (packProbeNotFound) {
                                notifyExtensionUninstalled(hubGen, cleanId, resolvedOwnerForMissing)
                            }
                            val removedSet = setOf(cleanId)
                            state.update { current ->
                                current.copy(
                                    hubParity = if (packProbeNotFound) {
                                        current.hubParity.copy(
                                            extensions = filterRemovedExtensionsForOwner(
                                                extensions = current.hubParity.extensions,
                                                removedIds = removedSet,
                                                targetOwner = resolvedOwnerForMissing,
                                                currentDefaultOwner = currentDefault,
                                            ),
                                        )
                                    } else {
                                        current.hubParity
                                    },
                                    extensions = if (packProbeNotFound) {
                                        current.extensions.copy(
                                            renamedAliases = pruneRenamedAliasesForRemoved(
                                                current.extensions.renamedAliases,
                                                removedSet,
                                                resolvedOwnerForMissing,
                                            ),
                                        )
                                    } else {
                                        current.extensions
                                    },
                                    extensionMarkets = current.extensionMarkets.copy(
                                        catalog = if (affectsCatalog) null else current.extensionMarkets.catalog,
                                        catalogLoading = if (shouldRefreshMissingCatalog) true else current.extensionMarkets.catalogLoading,
                                        uninstallPrompt = null,
                                        feedback = SpatialMarketFeedback(
                                            noticeKind = if (packProbeMissingManager) SpatialMarketNoticeKind.OwnerUnresolved else null,
                                            detail = if (packProbeMissingManager) null else SpatialExtensionMarketsModel.redactError(packProbeError, current.selectedLanguageTag),
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                        }
                    } else {
                        state.update { current ->
                            val prompt = current.extensionMarkets.uninstallPrompt ?: return@update current
                            if (prompt.extensionId != cleanId) return@update current
                            // R41-P2-5: If owner discovery failed on a non-legacy multi-manager prompt, dismiss the
                            // prompt AND surface an actionable localized OwnerUnresolved error immediately!
                            if (needsRemoteOwnerDiscovery && effectiveOwner == null && !prompt.legacyOwnerAllowed) {
                                return@update current.copy(
                                    extensionMarkets = current.extensionMarkets.copy(
                                        uninstallPrompt = null,
                                        feedback = SpatialMarketFeedback(
                                            noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                            isError = true,
                                        ),
                                    ),
                                )
                            }
                            val nextIsPack = resolvedPack ?: prompt.isPack
                            val probedDests = listOfNotNull(
                                probedDetail?.extension?.id?.trim()?.takeIf { it.isNotEmpty() && it != cleanId },
                                probedDetail?.extension?.upgrade?.renameTo?.trim()?.takeIf { it.isNotEmpty() && it != cleanId },
                                probedDetail?.extension?.upgrade?.marketId?.trim()?.takeIf { it.isNotEmpty() && it != cleanId },
                            )
                            val mergedKnownDests = if (probedDests.isEmpty()) prompt.knownDestinationIds else prompt.knownDestinationIds + probedDests
                            val resolvedOwnerForCheck = effectiveOwner ?: prompt.targetOwner
                            val currentDefaultForProbe = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                            if (probedDetail != null) {
                                val probedCanonicalId = probedDetail.extension.id.trim().ifBlank { cleanId }
                                val probedOwner = SpatialAssistantGovernanceModel.normalizeManager(probedDetail.extension.manager) ?: resolvedOwnerForCheck
                                // R61-P2-3: Record positive presence using `actualProbeStartObsSeq` allocated
                                // immediately BEFORE `api.extension(cleanId)` (after any async owner discovery)!
                                recordPositiveExtensionObservationLocked(
                                    hubGen = hubGen,
                                    owner = probedOwner,
                                    extensionId = probedCanonicalId,
                                    explicitSeq = actualProbeStartObsSeq,
                                )
                            }
                            val probedDeclaredMembers = probedDetail?.extensionPack
                                ?.mapNotNull { it.id.trim().takeIf(String::isNotEmpty) }
                                ?.toSet()
                                .orEmpty()
                            val mergedDeclaredMembers = prompt.declaredPackMemberIds + probedDeclaredMembers
                            val baselineOwnerAtProbe = if (
                                resolvedOwnerForCheck != null &&
                                    resolvedOwnerForCheck == prompt.targetOwner &&
                                    prompt.baselineOwnerInstalledIds.isNotEmpty()
                            ) {
                                prompt.baselineOwnerInstalledIds
                            } else {
                                ownerInstalledExtensionIdsLocked(resolvedOwnerForCheck, currentDefaultForProbe)
                            }
                            val installedPackMembersAtProbe = if (mergedDeclaredMembers.isNotEmpty()) {
                                baselineOwnerAtProbe.intersect(mergedDeclaredMembers)
                            } else {
                                prompt.installedPackMemberIds
                            }
                            val probedCanonForPrompt = probedDetail?.extension?.id?.trim()?.takeIf { it.isNotEmpty() && it != cleanId }
                            val nextProbedCanonObsSeq = when {
                                probedCanonForPrompt != null && actualProbeStartObsSeq > 0L -> actualProbeStartObsSeq
                                probedCanonForPrompt != null -> nextPositiveObsSeqLocked(hubGen)
                                else -> prompt.probedCanonicalObsSeq
                            }
                            val updatedPrompt = prompt.copy(
                                targetOwner = resolvedOwnerForCheck,
                                isPack = nextIsPack,
                                resolvingPack = false,
                                includeMembers = if (nextIsPack) prompt.includeMembers else false,
                                catalogDestinationId = prompt.catalogDestinationId ?: probedDests.firstOrNull(),
                                knownDestinationIds = mergedKnownDests,
                                declaredPackMemberIds = mergedDeclaredMembers,
                                installedPackMemberIds = installedPackMembersAtProbe,
                                baselineOwnerInstalledIds = baselineOwnerAtProbe,
                                probedCanonicalId = probedCanonForPrompt ?: prompt.probedCanonicalId,
                                probedCanonicalObsSeq = nextProbedCanonObsSeq,
                            )
                            val supersededDuringProbe = wasUninstallPromptSupersededSinceLocked(
                                prompt = updatedPrompt,
                                dispatchTargetOwner = resolvedOwnerForCheck,
                                sinceEpoch = probeStartNonUninstallEpoch,
                                currentDefaultOwner = currentDefaultForProbe,
                            ) || promptCanonicalIdentityChangedLocked(
                                prompt = updatedPrompt,
                                owner = resolvedOwnerForCheck,
                                currentDefaultOwner = currentDefaultForProbe,
                            )
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    uninstallPrompt = if (supersededDuringProbe) null else updatedPrompt,
                                ),
                            )
                        }
                    }
                }
                if (packProbeNotFound && !supersededByNewerInstall) {
                    onExtensionsChanged(hubGen)
                    if (shouldRefreshMissingCatalog) {
                        refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && uninstallPackProbeSeq == probeSeq) {
                        uninstallPackProbeJob = null
                        val prompt = state.value.extensionMarkets.uninstallPrompt
                        if (prompt != null && prompt.extensionId == cleanId && prompt.resolvingPack) {
                            state.update { current ->
                                val curPrompt = current.extensionMarkets.uninstallPrompt ?: return@update current
                                if (curPrompt.extensionId != cleanId) return@update current
                                if (needsRemoteOwnerDiscovery && curPrompt.targetOwner == null && !curPrompt.legacyOwnerAllowed) {
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            uninstallPrompt = null,
                                            feedback = SpatialMarketFeedback(
                                                noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                                isError = true,
                                            ),
                                        ),
                                    )
                                } else {
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            uninstallPrompt = curPrompt.copy(resolvingPack = false),
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
            }
        }
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && uninstallPackProbeSeq == probeSeq) {
                if (job.isActive) uninstallPackProbeJob = job
            } else {
                job.cancel()
            }
        }
    }

    fun updateUninstallOptions(
        keepData: Boolean,
        includeMembers: Boolean,
        expectedHubGen: Long? = null,
        expectedPromptToken: Long? = null,
    ) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            if (state.value.extensionMarkets.uninstalling) return
            val prompt = state.value.extensionMarkets.uninstallPrompt ?: return
            // R57-P1-2: Bind option changes strictly to the rendered prompt token when present.
            if (expectedPromptToken == null || prompt.promptToken != expectedPromptToken) return
            val nextIncludeMembers = if (prompt.isPack) includeMembers else false
            val currentDefaultForOpt = resolveConcreteDefaultOwnerLocked(currentGenLocked(), isDemo = isDemoLocked())
            val optOwner = prompt.targetOwner ?: if (prompt.fromMarketCatalog) currentDefaultForOpt else null
            val refreshBaseline = nextIncludeMembers && !prompt.includeMembers && !prompt.awaitingCascade
            val nextDeclaredMembers = if (refreshBaseline) {
                liveDeclaredPackMemberIdsLocked(
                    extensionId = prompt.extensionId,
                    owner = optOwner,
                    currentDefaultOwner = currentDefaultForOpt,
                    allowDefaultFallback = prompt.fromMarketCatalog,
                )?.takeIf { it.isNotEmpty() } ?: prompt.declaredPackMemberIds
            } else {
                prompt.declaredPackMemberIds
            }
            val nextBaselineOwner = if (refreshBaseline) {
                ownerInstalledExtensionIdsLocked(optOwner, currentDefaultForOpt)
            } else {
                prompt.baselineOwnerInstalledIds
            }
            val nextInstalledPack = if (refreshBaseline && nextDeclaredMembers.isNotEmpty()) {
                nextBaselineOwner.intersect(nextDeclaredMembers)
            } else {
                prompt.installedPackMemberIds
            }
            state.update {
                it.copy(
                    extensionMarkets = it.extensionMarkets.copy(
                        uninstallPrompt = prompt.copy(
                            keepData = keepData,
                            includeMembers = nextIncludeMembers,
                            declaredPackMemberIds = nextDeclaredMembers,
                            installedPackMemberIds = nextInstalledPack,
                            baselineOwnerInstalledIds = nextBaselineOwner,
                        ),
                    ),
                )
            }
        }
    }

    fun dismissUninstallPrompt(expectedHubGen: Long? = null, expectedPromptToken: Long? = null) {
        synchronized(hubStorageLock) {
            if (expectedHubGen != null && currentGenLocked() != expectedHubGen) return
            if (state.value.extensionMarkets.uninstalling) return
            val prompt = state.value.extensionMarkets.uninstallPrompt ?: return
            if (expectedPromptToken == null || prompt.promptToken != expectedPromptToken) return
            uninstallPackProbeJob?.cancel(); uninstallPackProbeJob = null; uninstallPackProbeSeq++
            state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(uninstallPrompt = null)) }
        }
    }

    fun confirmUninstall(
        cascade: Boolean = false,
        expectedHubGen: Long? = null,
        expectedPromptToken: Long? = null,
    ) {
        val hubGen: Long
        val seq: Long
        val prompt: SpatialUninstallPrompt
        val connection: OkHttpHubConnection?
        val startRoute: persona.core.hub.HubRoute?
        val startSocketGen: Long?
        val isDemo: Boolean
        val scope: CoroutineScope
        val api: ExtensionManagement?
        val dispatchTargetOwner: String?
        val requireLegacyAtUninstall: Boolean
        val startNonUninstallEpoch: Long
        val startReconnectEpoch: Long
        var shouldReloadStaleCatalog = false
        synchronized(hubStorageLock) {
            hubGen = currentGenLocked()
            if (expectedHubGen != null && hubGen != expectedHubGen) return
            if (isBusyWithInstallOrUninstallLocked()) return
            val livePrompt = state.value.extensionMarkets.uninstallPrompt ?: return
            if (livePrompt.resolvingPack) return
            // R57-P1-2: Strictly validate BOTH the rendered prompt token AND confirmation stage polarity
            // (`cascade == prompt.awaitingCascade`) under `hubStorageLock` so a captured callback from a superseded
            // cascade prompt can NEVER authorize a replacement prompt!
            if (cascade != livePrompt.awaitingCascade) return
            if (expectedPromptToken == null || livePrompt.promptToken != expectedPromptToken) return
            // R57-P1-1: Snapshot any newly learned owner-scoped rename destinations (from refreshed catalog, parity,
            // or selected detail) onto `prompt` at confirm time so clearing the catalog mid-flight never loses them!
            val currentDefaultAtConfirm = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
            val confirmOwner = livePrompt.targetOwner
                ?: if (livePrompt.fromMarketCatalog) currentDefaultAtConfirm else null
            // R59-P1-1 / R61-P1-1: Reject stale uninstall consent whenever canonical identity OR pack members
            // changed since prompt open/cascade!
            if (promptCanonicalIdentityChangedLocked(
                    prompt = livePrompt,
                    owner = confirmOwner,
                    currentDefaultOwner = currentDefaultAtConfirm,
                ) || packUninstallMembersChangedLocked(
                    prompt = livePrompt,
                    owner = confirmOwner,
                    currentDefaultOwner = currentDefaultAtConfirm,
                )
            ) {
                state.update { cur ->
                    cur.copy(extensionMarkets = cur.extensionMarkets.copy(uninstallPrompt = null))
                }
                return
            }
            val liveCatalogDests = if (catalogMatchesOwnerLocked(
                    owner = confirmOwner,
                    currentDefaultOwner = currentDefaultAtConfirm,
                    allowDefaultFallback = livePrompt.fromMarketCatalog,
                )
            ) {
                state.value.extensionMarkets.catalog?.extensions
                    ?.filter { it.renameFrom?.trim() == livePrompt.extensionId }
                    ?.mapNotNull { it.id.trim().takeIf { id -> id.isNotEmpty() && id != livePrompt.extensionId } }
                    .orEmpty()
            } else {
                emptyList()
            }
            val liveParityDests = state.value.hubParity.extensions
                .filter {
                    it.id == livePrompt.extensionId && extensionMatchesOwner(it.manager, confirmOwner, currentDefaultAtConfirm)
                }
                .flatMap { row ->
                    listOfNotNull(
                        row.upgrade?.renameTo?.trim()?.takeIf { id -> id.isNotEmpty() && id != livePrompt.extensionId },
                        row.upgrade?.marketId?.trim()?.takeIf { id -> id.isNotEmpty() && id != livePrompt.extensionId },
                    )
                }
            val liveDetailDests = selectedDetailUpgradeDestinationsLocked(
                extensionId = livePrompt.extensionId,
                owner = confirmOwner,
                currentDefaultOwner = currentDefaultAtConfirm,
                allowDefaultFallback = livePrompt.fromMarketCatalog,
            )
            val mergedConfirmDests = livePrompt.knownDestinationIds + liveCatalogDests + liveParityDests + liveDetailDests
            prompt = if (mergedConfirmDests.size != livePrompt.knownDestinationIds.size) {
                livePrompt.copy(
                    catalogDestinationId = livePrompt.catalogDestinationId ?: liveCatalogDests.firstOrNull()
                        ?: liveParityDests.firstOrNull() ?: liveDetailDests.firstOrNull(),
                    knownDestinationIds = mergedConfirmDests,
                )
            } else {
                livePrompt
            }
            connection = activeLiveConnectionLocked()
            startRoute = connection?.route?.value
            startSocketGen = connection?.currentHello?.value?.generation
            isDemo = isDemoLocked()
            scope = activeScopeLocked() ?: defaultScope
            api = if (isDemo) null else activeApiLocked(hubGen)
            startNonUninstallEpoch = nonUninstallCompletionEpochSeq
            startReconnectEpoch = reconnectEpoch
            // R37-P1-3 / R37-P2-7 / R43-P1-2 / R44-P1-1: Validate the concrete installation owner captured in the
            // uninstall prompt (never re-resolving a drifted default!), reject legacy prompts if a concrete manager
            // appeared, AND schedule a catalog replacement reload when clearing a stale legacy catalog!
            dispatchTargetOwner = prompt.targetOwner
            if (!isDemo && dispatchTargetOwner == null && (
                    !prompt.legacyOwnerAllowed ||
                        resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null ||
                        hasMultiManagerSignalsLocked()
                    )
            ) {
                val becameConcrete = prompt.legacyOwnerAllowed
                shouldReloadStaleCatalog = becameConcrete
                state.update { current ->
                    current.copy(
                        extensionMarkets = current.extensionMarkets.copy(
                            catalog = if (becameConcrete) null else current.extensionMarkets.catalog,
                            catalogOwner = if (becameConcrete) null else current.extensionMarkets.catalogOwner,
                            catalogLegacyAllowed = if (becameConcrete) false else current.extensionMarkets.catalogLegacyAllowed,
                            marketOwnerEpoch = if (becameConcrete) current.extensionMarkets.marketOwnerEpoch + 1L else current.extensionMarkets.marketOwnerEpoch,
                            uninstallPrompt = null,
                            feedback = SpatialMarketFeedback(
                                noticeKind = if (becameConcrete) {
                                    SpatialMarketNoticeKind.CatalogOwnerChanged
                                } else {
                                    SpatialMarketNoticeKind.OwnerUnresolved
                                },
                                isError = true,
                            ),
                        ),
                    )
                }
                requireLegacyAtUninstall = false
                seq = 0L
            } else {
                // R38-P1-1 / R42-P2-11: Go's merged GET /api/v1/extensions silently omits managers whose internal list RPC
                // failed (`server/internal/hub/ownership_lists.go:194-198,400-403,437-445`). Never locally reject a pinned
                // detail uninstall based on absence from a merged listing — dispatch DELETE strictly pinned to
                // `RequestManager(dispatchTargetOwner)` and classify authoritative server 404 responses instead!
                requireLegacyAtUninstall = !isDemo && dispatchTargetOwner == null && prompt.legacyOwnerAllowed
                uninstallJob?.cancel()
                seq = ++uninstallSeq
                uninstallRequireLegacy = requireLegacyAtUninstall
                state.update {
                    it.copy(
                        extensionMarkets = it.extensionMarkets.copy(
                            uninstallPrompt = prompt,
                            uninstalling = true,
                            feedback = null,
                        ),
                    )
                }
            }
        }
        if (shouldReloadStaleCatalog) {
            refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
            return
        }
        if (seq == 0L) return

        if (isDemo) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || uninstallSeq != seq) return
                // Mirror Wave 33 Demo dependency: removing feishu-connector while github-connector is active requires cascade!
                if (!cascade && prompt.extensionId == "feishu-connector") {
                    val github = state.value.hubParity.extensions.firstOrNull { it.id == "github-connector" }
                    if (github != null && github.status != "disabled") {
                        val cascadeTok = ++uninstallPromptSeq
                        state.update {
                            it.copy(
                                extensionMarkets = it.extensionMarkets.copy(
                                    uninstalling = false,
                                    uninstallPrompt = prompt.copy(
                                        awaitingCascade = true,
                                        cascadeDependents = listOf(ExtensionDependent(github.id, github.name)),
                                        promptToken = cascadeTok,
                                    ),
                                ),
                            )
                        }
                        return
                    }
                }
                // R24-P1-2 / R25-P2-6 / R36-P2-4 / R37-P2-7: Invoke owner-scoped invalidation ONCE under hubStorageLock
                // using the exact Demo governance owner (`null`) so zero ghost trust rows remain!
                notifyExtensionUninstalled(hubGen, prompt.extensionId, dispatchTargetOwner)
                state.update { current ->
                    val nextList = filterRemovedExtensionsForOwner(
                        extensions = current.hubParity.extensions,
                        removedIds = setOf(prompt.extensionId),
                        targetOwner = dispatchTargetOwner,
                    ).map { ext ->
                        if (cascade && prompt.extensionId == "feishu-connector" && ext.id == "github-connector") {
                            ext.copy(enabled = false, status = "disabled")
                        } else {
                            ext
                        }
                    }
                    val nextCatalog = buildDemoCatalogLocked(
                        current.extensionMarkets.searchQuery.trim(),
                        current.extensionMarkets.selectedMarketId,
                        overrideExtensions = nextList,
                    )
                    current.copy(
                        hubParity = current.hubParity.copy(extensions = nextList),
                        extensions = current.extensions.copy(
                            renamedAliases = pruneRenamedAliasesForRemoved(current.extensions.renamedAliases, setOf(prompt.extensionId), dispatchTargetOwner),
                        ),
                        extensionMarkets = current.extensionMarkets.copy(
                            catalog = if (current.extensionMarkets.catalog != null) nextCatalog else null,
                            uninstallPrompt = null,
                            uninstalling = false,
                            feedback = SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.Uninstalled),
                        ),
                    )
                }
            }
            return
        }

        if (api == null) {
            synchronized(hubStorageLock) {
                if (currentGenLocked() == hubGen && uninstallSeq == seq) {
                    uninstallRequireLegacy = false
                    state.update { it.copy(extensionMarkets = it.extensionMarkets.copy(uninstalling = false)) }
                }
            }
            return
        }

        val job = scope.launchTracked(Dispatchers.IO, start = CoroutineStart.LAZY) {
            var reloadAfterConcreteCancel = false
            var reconcileAfterProbeCancel = false
            var handledHttpOutcome = false
            var committedHttpState = false
            var definitiveRemovalForCancel: ExtensionRemoval? = null
            var definitivePartialForCancel: ExtensionPartialUninstall? = null
            var resolvedPrimaryIdsForCancel: Set<String> = emptySet()
            val verifiedPresentByProbe = ArrayList<Triple<String, String?, Long>>()
            try {
                // R44-P1-1 / R44-P1-2: Legacy-originated uninstalls MUST run live discovery + locked final
                // ownership validation + atomic OkHttp enqueue before dispatching destructive DELETE!
                var reloadOnConcreteOwner = false
                if (requireLegacyAtUninstall) {
                    when (fetchConcreteDefaultManagerOutcome(hubGen, connection)) {
                        is ManagerDiscoveryOutcome.Resolved -> {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && uninstallSeq == seq) {
                                    uninstallJob = null
                                    uninstallRequireLegacy = false
                                    reloadOnConcreteOwner = true
                                    state.update { current ->
                                        current.copy(
                                            extensionMarkets = current.extensionMarkets.copy(
                                                catalog = null,
                                                catalogOwner = null,
                                                catalogLegacyAllowed = false,
                                                marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                                uninstallPrompt = null,
                                                uninstalling = false,
                                                feedback = SpatialMarketFeedback(
                                                    noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                                    isError = true,
                                                ),
                                            ),
                                        )
                                    }
                                }
                            }
                            if (reloadOnConcreteOwner) {
                                refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                            }
                            return@launchTracked
                        }
                        ManagerDiscoveryOutcome.Unresolved -> {
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && uninstallSeq == seq) {
                                    uninstallJob = null
                                    uninstallRequireLegacy = false
                                    state.update { current ->
                                        current.copy(
                                            extensionMarkets = current.extensionMarkets.copy(
                                                uninstallPrompt = null,
                                                uninstalling = false,
                                                feedback = SpatialMarketFeedback(
                                                    noticeKind = SpatialMarketNoticeKind.OwnerUnresolved,
                                                    isError = true,
                                                ),
                                            ),
                                        )
                                    }
                                }
                            }
                            return@launchTracked
                        }
                        ManagerDiscoveryOutcome.LegacyUnsupported -> Unit
                    }
                }
                val beforeUninstallDispatchLocked: () -> Boolean = {
                    val stillValid = currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        uninstallSeq == seq
                    val curDefaultAtDispatch = if (stillValid) resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) else null
                    if (!stillValid) {
                        false
                    } else if (reconnectEpoch != startReconnectEpoch ||
                        promptCanonicalIdentityChangedLocked(
                            prompt = prompt,
                            owner = dispatchTargetOwner,
                            currentDefaultOwner = curDefaultAtDispatch,
                        ) ||
                        wasUninstallPromptSupersededSinceLocked(
                            prompt = prompt,
                            dispatchTargetOwner = dispatchTargetOwner,
                            sinceEpoch = startNonUninstallEpoch,
                            currentDefaultOwner = curDefaultAtDispatch,
                        )
                    ) {
                        // R55-P1-2 / R56-P1-5: Either a reconnect occurred OR a matching upgrade/install completed
                        // after confirmation and BEFORE DELETE dispatch! Abort cleanly before hitting the wire!
                        uninstallJob = null
                        uninstallRequireLegacy = false
                        if (uninstallDispatchedSeq == seq) uninstallDispatchedSeq = 0L
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    uninstallPrompt = null,
                                    uninstalling = false,
                                ),
                            )
                        }
                        false
                    } else if (requireLegacyAtUninstall && (resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false) != null || hasMultiManagerSignalsLocked() || defaultManagerDiscovery?.isOwnershipInvalidatedLocked(hubGen) == true)) {
                        uninstallJob = null
                        uninstallRequireLegacy = false
                        if (uninstallDispatchedSeq == seq) uninstallDispatchedSeq = 0L
                        reloadOnConcreteOwner = true
                        state.update { current ->
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    catalog = null,
                                    catalogOwner = null,
                                    catalogLegacyAllowed = false,
                                    marketOwnerEpoch = current.extensionMarkets.marketOwnerEpoch + 1L,
                                    uninstallPrompt = null,
                                    uninstalling = false,
                                    feedback = SpatialMarketFeedback(
                                        noticeKind = SpatialMarketNoticeKind.CatalogOwnerChanged,
                                        isError = true,
                                    ),
                                ),
                            )
                        }
                        false
                    } else {
                        // R73-P2-1 / R73-P2-3: Preserve validated dispatch-time primary IDs (including canonical
                        // rename targets) BEFORE DELETE hits the wire so mid-flight alias pruning or canonical
                        // WS-first events never lose canonical identity!
                        val dispatchPrimaryIds = resolveUninstallPrimaryIdsLocked(
                            prompt = prompt,
                            dispatchTargetOwner = dispatchTargetOwner,
                            currentDefaultOwner = curDefaultAtDispatch,
                        )
                        resolvedPrimaryIdsForCancel = dispatchPrimaryIds
                        activeUninstallPrimaryIdsBySeq[seq] = dispatchPrimaryIds
                        true
                    }
                }
                // R37-P1-3 / R44-P1-1 / R55-P1-2 / R56-P1-2: Bind BOTH concrete and legacy live DELETEs to the
                // captured live route & ready socket generation, performing completion-epoch validation, dispatch
                // marking (`uninstallDispatchedSeq = seq`), and request initiation atomically under `hubStorageLock`!
                val result = runCatching {
                    val queryParams = buildList {
                        add("keep_data" to if (prompt.keepData) "1" else "0")
                        if (cascade) add("cascade" to "1")
                        if (prompt.includeMembers) add("members" to "1")
                    }
                    if (apiProvider == null && connection != null) {
                        val body = executeAtomicUninstallHttp(
                            hubGen = hubGen,
                            connection = connection,
                            expectedRoute = startRoute,
                            expectedSocketGen = startSocketGen,
                            extensionId = prompt.extensionId,
                            targetOwner = dispatchTargetOwner,
                            queryParams = queryParams,
                            uninstallSeqToMark = seq,
                            beforeEnqueueLocked = beforeUninstallDispatchLocked,
                        )
                        runCatching { JsonCodec.decodeFromString<ExtensionRemoval>(body) }.getOrDefault(ExtensionRemoval())
                    } else {
                        coroutineScope {
                            val requestParent = SupervisorJob(coroutineContext.job)
                            var deferred: Deferred<ExtensionRemoval>? = null
                            try {
                                onBeforeUninstallEnqueueForTest?.invoke()
                                val outcome = synchronized(hubStorageLock) {
                                    when {
                                        currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || uninstallSeq != seq -> -1
                                        !beforeUninstallDispatchLocked() -> 0
                                        else -> {
                                            uninstallDispatchedSeq = seq
                                            deferred = async(
                                                context = requestParent + requestManagerContext(dispatchTargetOwner),
                                                start = CoroutineStart.UNDISPATCHED,
                                            ) {
                                                currentCoroutineContext().ensureActive()
                                                api.uninstall(
                                                    id = prompt.extensionId,
                                                    keepData = prompt.keepData,
                                                    cascade = cascade,
                                                    members = prompt.includeMembers,
                                                )
                                            }
                                            1
                                        }
                                    }
                                }
                                when (outcome) {
                                    -1 -> throw CancellationException("Hub connection superseded")
                                    0 -> throw LegacyMarketDispatchAbortedException()
                                }
                                (deferred ?: throw HubFailure(HubError.NoNetwork)).await()
                            } finally {
                                requestParent.cancel()
                            }
                        }
                    }
                }
                val err = result.exceptionOrNull()
                if (err is CancellationException) throw err
                if (err is LegacyMarketDispatchAbortedException) {
                    if (reloadOnConcreteOwner) {
                        refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                    }
                    return@launchTracked
                }
                var removedOk = false
                var partialRemoved = false
                var shouldRefreshCatalog = false
                var confirmedRemovedIds: List<String> = emptyList()
                // R69-P2-2 / R70-P2-1 / R70-P2-2: Classify definitive HTTP DELETE outcomes (200, PartialUninstall,
                // HasDependents, missingManager, 4xx != 404/408) AND publish the definitive sequence marker under
                // `hubStorageLock` BEFORE suspending on optional post-DELETE presence probes so a concurrent
                // ambiguous GET 404 can never inject stale DELETE #1 warnings during the probe!
                definitiveRemovalForCancel = result.getOrNull()
                definitivePartialForCancel = result.exceptionOrNull() as? ExtensionPartialUninstall
                val deleteReturnedDefinitiveOutcome = result.isSuccess || (
                    result.exceptionOrNull()?.let { failure ->
                        failure is ExtensionHasDependents ||
                            failure is ExtensionPartialUninstall ||
                            isNoManagerError(failure) ||
                            (failure as? HubFailure)?.status?.let { st -> st in 400..499 && st != 404 && st != 408 } == true
                    } == true
                    )
                if (deleteReturnedDefinitiveOutcome) {
                    handledHttpOutcome = true
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && uninstallSeq == seq) {
                            definitiveRejectedUninstallSeqs.addLast(seq)
                            while (definitiveRejectedUninstallSeqs.size > 16) definitiveRejectedUninstallSeqs.removeFirst()
                        }
                    }
                }
                // R58-F3: If an intervening install/upgrade (such as a bundled pack reinstall!) completed on this
                // owner while DELETE was in flight, verify any ambiguous removed members via a fresh owner-pinned
                // `api.extension(id)` GET BEFORE destructive eviction so reopened/bundled members are preserved while
                // genuinely absent members are still removed cleanly!
                var probeAmbiguousIds: List<String> = emptyList()
                var nonUninstallEpochBeforeProbe = 0L
                val rawCandidatesForProbe: List<String>? = result.fold(
                    onSuccess = { removal ->
                        (listOf(prompt.extensionId) + removal.removedMembers.orEmpty())
                            .mapNotNull { it.trim().takeIf(String::isNotEmpty) }
                            .distinct()
                    },
                    onFailure = { failure ->
                        if (failure is ExtensionPartialUninstall) {
                            failure.removed.mapNotNull { it.trim().takeIf(String::isNotEmpty) }.distinct()
                        } else {
                            null
                        }
                    },
                )
                if (rawCandidatesForProbe != null) {
                    synchronized(hubStorageLock) {
                        if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || uninstallSeq != seq) {
                            return@launchTracked
                        }
                        val earliestObs = earliestNonUninstallObsSeqAfterLocked(dispatchTargetOwner, startNonUninstallEpoch)
                        if (earliestObs != null) {
                            nonUninstallEpochBeforeProbe = nonUninstallCompletionEpochSeq
                            val curDefault = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                            val primaryIds = resolvedPrimaryIdsForCancel + resolveUninstallPrimaryIdsLocked(
                                prompt = prompt,
                                dispatchTargetOwner = dispatchTargetOwner,
                                currentDefaultOwner = curDefault,
                            )
                            resolvedPrimaryIdsForCancel = primaryIds
                            val fullCandidates = if (result.isSuccess) {
                                (primaryIds + rawCandidatesForProbe)
                                    .mapNotNull { it.trim().takeIf(String::isNotEmpty) }
                                    .distinct()
                            } else {
                                rawCandidatesForProbe
                            }
                            val promptReinstalled = (seq in supersededUninstallSeqs) ||
                                wasUninstallPromptSupersededSinceLocked(
                                    prompt = prompt,
                                    dispatchTargetOwner = dispatchTargetOwner,
                                    sinceEpoch = startNonUninstallEpoch,
                                    currentDefaultOwner = curDefault,
                                    includePackMemberDrift = false,
                                )
                            // R61-P2-7: Never skip post-completion verification of confirmed DELETE target
                            // (`primaryIds`) solely because of a pre-completion listing taken after an unrelated
                            // upgrade; only skip when target-specific replacement evidence exists!
                            probeAmbiguousIds = fullCandidates.filterNot { id ->
                                wasNonUninstallCompletedSinceLocked(dispatchTargetOwner, id, startNonUninstallEpoch) ||
                                    (promptReinstalled && id in primaryIds) ||
                                    (id !in primaryIds && hasPostInstallPositiveObservationLocked(dispatchTargetOwner, id, earliestObs, curDefault))
                            }
                        }
                    }
                }
                val verifiedAbsentByProbe = HashMap<String, Pair<Long, Boolean>>()
                if (probeAmbiguousIds.isNotEmpty()) {
                    for (candidateId in probeAmbiguousIds) {
                        // R59-P2-2: Stamp each ambiguous-member verification GET with a fresh monotonic observation seq
                        // and detail-open baseline immediately BEFORE dispatching so any newer user-initiated detail
                        // load supersedes a lagging 404!
                        val (probeStartSeq, hadDetailBeforeProbe) = synchronized(hubStorageLock) {
                            if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || uninstallSeq != seq) {
                                return@launchTracked
                            }
                            nextPositiveObsSeqLocked(hubGen) to isMatchingDetailLoadedLocked(dispatchTargetOwner, candidateId)
                        }
                        val probeRes = runCatching {
                            withContext(requestManagerContext(dispatchTargetOwner)) {
                                api.extension(candidateId)
                            }
                        }
                        val probeErr = probeRes.exceptionOrNull()
                        if (probeErr is CancellationException) {
                            // R70-P2-2: Optional post-DELETE presence probe cancellation MUST NOT discard an already
                            // received authoritative HTTP 200 / PartialUninstall outcome! If only the probe call was
                            // canceled while this coroutine remains active, break into normal HTTP commit (leaving
                            // uncertain IDs un-evicted for `onExtensionsChanged` reconciliation); if the parent job
                            // itself was canceled, rethrow into `finally` which still retires the prompt & publishes
                            // authoritative HTTP warnings/partial report!
                            if (!coroutineContext.isActive) throw probeErr
                            break
                        }
                        if (probeRes.isSuccess) {
                            val detail = probeRes.getOrNull()
                            val presentOwner = SpatialAssistantGovernanceModel.normalizeManager(detail?.extension?.manager) ?: dispatchTargetOwner
                            val presentCanonical = detail?.extension?.id?.trim()?.ifBlank { candidateId } ?: candidateId
                            // R73-P2-2: Publish positive probe presence IMMEDIATELY under `hubStorageLock` (with live
                            // connection guards!) so an older ambiguous GET 404 finishing while a subsequent member
                            // probe suspends can NEVER evict an already confirmed-present target!
                            synchronized(hubStorageLock) {
                                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || isDemoLocked()) {
                                    return@launchTracked
                                }
                                recordPositiveExtensionObservationLocked(hubGen, presentOwner, presentCanonical, explicitSeq = probeStartSeq)
                                if (presentCanonical != candidateId) {
                                    recordPositiveExtensionObservationLocked(hubGen, presentOwner, candidateId, explicitSeq = probeStartSeq)
                                }
                                if (uninstallSeq != seq) {
                                    return@launchTracked
                                }
                            }
                            verifiedPresentByProbe.add(Triple(candidateId, presentOwner, probeStartSeq))
                            if (presentCanonical != candidateId) {
                                verifiedPresentByProbe.add(Triple(presentCanonical, presentOwner, probeStartSeq))
                            }
                        } else if (probeErr is HubFailure &&
                            (probeErr.status == 404 || probeErr.status == 410) &&
                            !(probeErr.status == 404 && probeErr.code.equals("no_manager", ignoreCase = true))
                        ) {
                            verifiedAbsentByProbe[candidateId] = probeStartSeq to hadDetailBeforeProbe
                        }
                    }
                }
                synchronized(hubStorageLock) {
                    if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || uninstallSeq != seq) {
                        return@launchTracked
                    }
                    handledHttpOutcome = true
                    committedHttpState = true
                    uninstallJob = null
                    uninstallRequireLegacy = false
                    val wasDispatchedOnWire = uninstallDispatchedSeq == seq
                    if (uninstallDispatchedSeq == seq) uninstallDispatchedSeq = 0L
                    val earliestInterveningInstallObsSeq = earliestNonUninstallObsSeqAfterLocked(
                        owner = dispatchTargetOwner,
                        sinceEpoch = startNonUninstallEpoch,
                    )
                    activeLocalUninstallStartBySeq.remove(seq)
                    val wasRecordedSuperseded = supersededUninstallSeqs.remove(seq)
                    val wasPackMemberDrifted = packMemberDriftedUninstallSeqs.remove(seq)
                    val wasWsObservedUninstall = wsObservedUninstallSeqs.remove(seq)
                    val wsAlreadyEvictedIds = wsObservedUninstallRemovedIdsBySeq.remove(seq).orEmpty()
                    val wsObservedWarnings = wsObservedUninstallWarningsBySeq.remove(seq).orEmpty()
                    val currentDefaultOwner = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                    val probeAbsentStillValid = earliestInterveningInstallObsSeq != null &&
                        nonUninstallEpochBeforeProbe > 0L &&
                        nonUninstallCompletionEpochSeq == nonUninstallEpochBeforeProbe
                    fun isConfirmedAbsentByProbeLocked(candidateId: String): Boolean {
                        if (!probeAbsentStillValid) return false
                        val (probeStartSeq, hadDetailBeforeProbe) = verifiedAbsentByProbe[candidateId] ?: return false
                        if (hasPostInstallPositiveObservationLocked(
                                owner = dispatchTargetOwner,
                                extensionId = candidateId,
                                sinceObsSeq = probeStartSeq,
                                currentDefaultOwner = currentDefaultOwner,
                            )
                        ) {
                            return false
                        }
                        if (!hadDetailBeforeProbe && isMatchingDetailLoadedLocked(dispatchTargetOwner, candidateId)) {
                            return false
                        }
                        return true
                    }
                    result.onSuccess { removal ->
                        removedOk = true
                        // R23-P1-3 / R24-P1-2 / R37-P1-3 / R46-P2-9 / R47-P2-8 / R57-P2-3 / R58-F3 / R58-F10 / R59-P2-2 / R59-P2-7 / R60-P2-9:
                        // Filter each candidate ID against explicit completions, post-install positive presence
                        // observations, and ordered owner-pinned GET verification; evaluate target supersession
                        // strictly WITHOUT pack-member drift so removing a member during DELETE never suppresses
                        // genuine pack target removal or cleanup warnings!
                        val promptTargetReinstalledOrUpgraded = wasRecordedSuperseded ||
                            wasUninstallPromptSupersededSinceLocked(
                                prompt = prompt,
                                dispatchTargetOwner = dispatchTargetOwner,
                                sinceEpoch = startNonUninstallEpoch,
                                currentDefaultOwner = currentDefaultOwner,
                                includePackMemberDrift = false,
                            )
                        val primaryIds = resolvedPrimaryIdsForCancel + resolveUninstallPrimaryIdsLocked(
                            prompt = prompt,
                            dispatchTargetOwner = dispatchTargetOwner,
                            currentDefaultOwner = currentDefaultOwner,
                        )
                        val candidateRemovedIds = (primaryIds + removal.removedMembers.orEmpty())
                            .mapNotNull { it.trim().takeIf(String::isNotEmpty) }
                            .distinct()
                        confirmedRemovedIds = candidateRemovedIds.filterNot { id ->
                            wasNonUninstallCompletedSinceLocked(dispatchTargetOwner, id, startNonUninstallEpoch) ||
                                (promptTargetReinstalledOrUpgraded && id in primaryIds) ||
                                (earliestInterveningInstallObsSeq != null && (
                                    if (id in primaryIds) {
                                        !isConfirmedAbsentByProbeLocked(id)
                                    } else {
                                        hasPostInstallPositiveObservationLocked(
                                            owner = dispatchTargetOwner,
                                            extensionId = id,
                                            sinceObsSeq = earliestInterveningInstallObsSeq,
                                            currentDefaultOwner = currentDefaultOwner,
                                        ) || !isConfirmedAbsentByProbeLocked(id)
                                    }
                                    ))
                        }
                        // R60-P2-11 / R61-P2-9: Retain bounded one-shot completed-uninstall ordering evidence ONLY
                        // when DELETE actually dispatched on wire AND its WS uninstall event has NOT already arrived!
                        if (wasDispatchedOnWire && !wasWsObservedUninstall) {
                            recordCompletedLocalUninstallLocked(
                                owner = dispatchTargetOwner,
                                removedIds = candidateRemovedIds,
                                startNonUninstallEpoch = startNonUninstallEpoch,
                                completedObsSeq = nextPositiveObsSeqLocked(hubGen),
                            )
                        }
                        val idsToEvictNow = confirmedRemovedIds.filterNot {
                            it in wsAlreadyEvictedIds || wasRemovedIdAlreadyNotifiedForSeqLocked(seq, it)
                        }
                        idsToEvictNow.forEach { removedId ->
                            recordNotifiedRemovedIdLocked(seq, removedId)
                            notifyExtensionUninstalled(hubGen, removedId, dispatchTargetOwner)
                        }
                        onExtensionRowMutatedLocked(hubGen)
                        val evictSet = idsToEvictNow.toSet()
                        val warnings = removal.warnings.orEmpty().filter(String::isNotBlank).ifEmpty { wsObservedWarnings }
                        val m = state.value.extensionMarkets
                        val catalogOwnerNorm = SpatialAssistantGovernanceModel.normalizeManager(m.catalogOwner)
                        val catalogWasInFlight = m.catalogLoading || catalogJob?.isActive == true
                        val affectsCatalog = dispatchTargetOwner == null || catalogOwnerNorm == null || catalogOwnerNorm == dispatchTargetOwner || catalogWasInFlight
                        val hadCatalogOrLoading = m.catalog != null || catalogWasInFlight
                        if (affectsCatalog && hadCatalogOrLoading) {
                            catalogJob?.cancel(); catalogJob = null; catalogSeq++
                        }
                        shouldRefreshCatalog = affectsCatalog && (hadCatalogOrLoading || m.activeTab == SpatialExtensionsTab.Market)
                        // R59-P2-7 / R61-P2-7: Require target-specific replacement evidence OR post-completion GET
                        // verification confirming presence before suppressing confirmed target removal/warnings —
                        // NEVER a pre-completion mid-flight listing taken after an unrelated upgrade!
                        val verifiedPresentIds = verifiedPresentByProbe.mapTo(HashSet()) { it.first }
                        val targetActuallySuperseded = promptTargetReinstalledOrUpgraded || (
                            primaryIds.isNotEmpty() && primaryIds.any { id ->
                                wasNonUninstallCompletedSinceLocked(dispatchTargetOwner, id, startNonUninstallEpoch) ||
                                    id in verifiedPresentIds
                            }
                            )
                        state.update { current ->
                            // R35-P2-1 / R36-P2-4 / R37-P1-3 / R57-P2-3 / R58-F10: Only evict non-superseded IDs not already evicted by WS!
                            current.copy(
                                hubParity = if (evictSet.isEmpty()) {
                                    current.hubParity
                                } else {
                                    current.hubParity.copy(
                                        extensions = filterRemovedExtensionsForOwner(
                                            extensions = current.hubParity.extensions,
                                            removedIds = evictSet,
                                            targetOwner = dispatchTargetOwner,
                                            currentDefaultOwner = currentDefaultOwner,
                                        ),
                                    )
                                },
                                extensions = if (evictSet.isEmpty()) {
                                    current.extensions
                                } else {
                                    current.extensions.copy(
                                        renamedAliases = pruneRenamedAliasesForRemoved(current.extensions.renamedAliases, evictSet, dispatchTargetOwner),
                                    )
                                },
                                extensionMarkets = current.extensionMarkets.copy(
                                    catalog = if (affectsCatalog) null else current.extensionMarkets.catalog,
                                    catalogLoading = if (shouldRefreshCatalog) true else current.extensionMarkets.catalogLoading,
                                    uninstallPrompt = null,
                                    uninstalling = false,
                                    removalWarnings = if (warnings.isNotEmpty() && !targetActuallySuperseded) {
                                        SpatialRemovalWarningsNotice(prompt.extensionName, warnings)
                                    } else {
                                        current.extensionMarkets.removalWarnings
                                    },
                                    feedback = if (warnings.isEmpty() && !targetActuallySuperseded) {
                                        SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.Uninstalled)
                                    } else {
                                        null
                                    },
                                ),
                            )
                        }
                    }.onFailure { failure ->
                        // R56-P1-3 / R56-P1-5 / R57-P1-1 / R58-F10: Recheck recorded supersession, WS-first uninstall,
                        // reconnect epoch, socket liveness, and non-uninstall completion watermarks BEFORE restoring
                        // or retaining ANY failed uninstall prompt (`409 has_dependents` or retryable errors)!
                        val socketRetiredSinceDispatch = apiProvider == null && connection != null && (
                            startSocketGen == null ||
                                readySocketGen != startSocketGen ||
                                connection.currentHello.value?.generation != startSocketGen
                            )
                        val reinstalledOrUpgradedSinceDispatch = wasRecordedSuperseded ||
                            wasUninstallPromptSupersededSinceLocked(
                                prompt = prompt,
                                dispatchTargetOwner = dispatchTargetOwner,
                                sinceEpoch = startNonUninstallEpoch,
                                currentDefaultOwner = currentDefaultOwner,
                                includePackMemberDrift = false,
                            )
                        val packMembersDriftedSinceDispatch = wasPackMemberDrifted ||
                            promptCanonicalIdentityChangedLocked(
                                prompt = prompt,
                                owner = dispatchTargetOwner,
                                currentDefaultOwner = currentDefaultOwner,
                            ) ||
                            packUninstallMembersChangedLocked(
                                prompt = prompt,
                                owner = dispatchTargetOwner,
                                currentDefaultOwner = currentDefaultOwner,
                                sinceEpoch = startNonUninstallEpoch,
                            )
                        val supersededSinceDispatch = reinstalledOrUpgradedSinceDispatch ||
                            packMembersDriftedSinceDispatch ||
                            wasWsObservedUninstall ||
                            reconnectEpoch != startReconnectEpoch ||
                            socketRetiredSinceDispatch
                        when (failure) {
                            is ExtensionHasDependents -> {
                                definitiveRejectedUninstallSeqs.addLast(seq)
                                while (definitiveRejectedUninstallSeqs.size > 16) definitiveRejectedUninstallSeqs.removeFirst()
                                // R40-P1-2 / R56-P1-3 / R57-P1-2 / R58-F1: Only reinstate the cascade confirmation
                                // prompt if STILL on the exact matching `(extensionId, targetOwner)` view AND NOT
                                // superseded, preserving BOTH confirm-time and mid-flight rename evidence!
                                state.update { current ->
                                    val liveCurPrompt = current.extensionMarkets.uninstallPrompt
                                        ?.takeIf { it.promptToken == prompt.promptToken }
                                    val enrichedPrompt = if (liveCurPrompt != null && liveCurPrompt.knownDestinationIds.isNotEmpty()) {
                                        val mergedDests = prompt.knownDestinationIds + liveCurPrompt.knownDestinationIds
                                        prompt.copy(
                                            catalogDestinationId = prompt.catalogDestinationId ?: liveCurPrompt.catalogDestinationId,
                                            knownDestinationIds = mergedDests,
                                        )
                                    } else {
                                        prompt
                                    }
                                    val promptOwner = SpatialAssistantGovernanceModel.normalizeManager(enrichedPrompt.targetOwner)
                                    val stillOnMatchingView = !supersededSinceDispatch && if (enrichedPrompt.fromMarketCatalog) {
                                        val marketOwner = SpatialAssistantGovernanceModel.normalizeManager(
                                            current.extensionMarkets.catalogOwner ?: currentDefaultOwner,
                                        )
                                        current.extensionMarkets.activeTab == SpatialExtensionsTab.Market &&
                                            current.extensions.selectedExtensionId == null &&
                                            (enrichedPrompt.legacyOwnerAllowed || (promptOwner != null && promptOwner == marketOwner))
                                    } else if (enrichedPrompt.openedFromDetail) {
                                        val selId = current.extensions.selectedExtensionId
                                            ?: current.extensions.selectedDetail?.extension?.id
                                        val selOwner = SpatialAssistantGovernanceModel.normalizeManager(
                                            current.extensions.selectedDetail?.extension?.manager
                                                ?: current.extensions.selectedExtensionManager,
                                        )
                                        selId == enrichedPrompt.extensionId &&
                                            (promptOwner == selOwner || (enrichedPrompt.legacyOwnerAllowed && selOwner == null))
                                    } else {
                                        current.extensions.selectedExtensionId == null &&
                                            (enrichedPrompt.legacyOwnerAllowed || current.extensionMarkets.activeTab != SpatialExtensionsTab.Market)
                                    }
                                    if (stillOnMatchingView) {
                                        val cascadeTok = ++uninstallPromptSeq
                                        current.copy(
                                            extensionMarkets = current.extensionMarkets.copy(
                                                uninstalling = false,
                                                uninstallPrompt = enrichedPrompt.copy(
                                                    awaitingCascade = true,
                                                    cascadeDependents = failure.dependents,
                                                    promptToken = cascadeTok,
                                                ),
                                                feedback = null,
                                            ),
                                        )
                                    } else {
                                        val showWsSuccess = wasWsObservedUninstall && !reinstalledOrUpgradedSinceDispatch
                                        current.copy(
                                            extensionMarkets = current.extensionMarkets.copy(
                                                uninstalling = false,
                                                uninstallPrompt = null,
                                                removalWarnings = if (showWsSuccess && wsObservedWarnings.isNotEmpty()) {
                                                    SpatialRemovalWarningsNotice(enrichedPrompt.extensionName, wsObservedWarnings)
                                                } else {
                                                    current.extensionMarkets.removalWarnings
                                                },
                                                feedback = when {
                                                    showWsSuccess && wsObservedWarnings.isEmpty() ->
                                                        SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.Uninstalled)
                                                    supersededSinceDispatch -> null
                                                    else -> SpatialMarketFeedback(
                                                        noticeKind = SpatialMarketNoticeKind.UninstallHasDependents,
                                                        isError = true,
                                                    )
                                                },
                                            ),
                                        )
                                    }
                                }
                            }
                            is ExtensionPartialUninstall -> {
                                partialRemoved = true
                                // R23-P1-3 / R24-P1-2 / R57-P2-3 / R58-F3: Filter each reported removed member
                                // individually against explicit reinstalls, post-install positive observations, and
                                // owner-pinned GET verification before evicting!
                                val promptTargetSuperseded = reinstalledOrUpgradedSinceDispatch
                                confirmedRemovedIds = failure.removed
                                    .mapNotNull { it.trim().takeIf(String::isNotEmpty) }
                                    .distinct()
                                    .filterNot { id ->
                                        wasNonUninstallCompletedSinceLocked(dispatchTargetOwner, id, startNonUninstallEpoch) ||
                                            (promptTargetSuperseded && id == prompt.extensionId) ||
                                            (earliestInterveningInstallObsSeq != null && (
                                                hasPostInstallPositiveObservationLocked(
                                                    owner = dispatchTargetOwner,
                                                    extensionId = id,
                                                    sinceObsSeq = earliestInterveningInstallObsSeq,
                                                    currentDefaultOwner = currentDefaultOwner,
                                                ) || !isConfirmedAbsentByProbeLocked(id)
                                                ))
                                    }
                                val idsToEvictNow = confirmedRemovedIds.filterNot {
                                    it in wsAlreadyEvictedIds || wasRemovedIdAlreadyNotifiedForSeqLocked(seq, it)
                                }
                                idsToEvictNow.forEach { removedId ->
                                    recordNotifiedRemovedIdLocked(seq, removedId)
                                    notifyExtensionUninstalled(hubGen, removedId, dispatchTargetOwner)
                                }
                                if (wasDispatchedOnWire && !wasWsObservedUninstall) {
                                    recordCompletedLocalUninstallLocked(
                                        owner = dispatchTargetOwner,
                                        removedIds = failure.removed.mapNotNull { it.trim().takeIf(String::isNotEmpty) },
                                        startNonUninstallEpoch = startNonUninstallEpoch,
                                        completedObsSeq = nextPositiveObsSeqLocked(hubGen),
                                    )
                                }
                                val evictSet = idsToEvictNow.toSet()
                                // R43-P2-1: Fence & invalidate affected or in-flight catalog ATOMICALLY inside this critical section!
                                val m = state.value.extensionMarkets
                                val catalogOwnerNorm = SpatialAssistantGovernanceModel.normalizeManager(m.catalogOwner)
                                val catalogWasInFlight = m.catalogLoading || catalogJob?.isActive == true
                                val affectsCatalog = dispatchTargetOwner == null || catalogOwnerNorm == null || catalogOwnerNorm == dispatchTargetOwner || catalogWasInFlight
                                val hadCatalogOrLoading = m.catalog != null || catalogWasInFlight
                                if (affectsCatalog && hadCatalogOrLoading) {
                                    catalogJob?.cancel(); catalogJob = null; catalogSeq++
                                }
                                shouldRefreshCatalog = affectsCatalog && (hadCatalogOrLoading || m.activeTab == SpatialExtensionsTab.Market)
                                state.update { current ->
                                    current.copy(
                                        hubParity = if (evictSet.isEmpty()) {
                                            current.hubParity
                                        } else {
                                            current.hubParity.copy(
                                                extensions = filterRemovedExtensionsForOwner(
                                                    extensions = current.hubParity.extensions,
                                                    removedIds = evictSet,
                                                    targetOwner = dispatchTargetOwner,
                                                    currentDefaultOwner = currentDefaultOwner,
                                                ),
                                            )
                                        },
                                        extensions = if (evictSet.isEmpty()) {
                                            current.extensions
                                        } else {
                                            current.extensions.copy(
                                                renamedAliases = pruneRenamedAliasesForRemoved(current.extensions.renamedAliases, evictSet, dispatchTargetOwner),
                                            )
                                        },
                                        extensionMarkets = current.extensionMarkets.copy(
                                            catalog = if (affectsCatalog) null else current.extensionMarkets.catalog,
                                            catalogLoading = if (shouldRefreshCatalog) true else current.extensionMarkets.catalogLoading,
                                            uninstalling = false,
                                            uninstallPrompt = null,
                                            partialUninstall = SpatialPartialUninstallReport(
                                                extensionName = prompt.extensionName,
                                                removed = failure.removed,
                                                failed = failure.failed,
                                                remaining = failure.remaining,
                                            ),
                                            feedback = null,
                                        ),
                                    )
                                }
                            }
                            else -> {
                                val missingManager = isNoManagerError(failure)
                                val notInstalled = !missingManager && (failure as? HubFailure)?.status == 404
                                val isDefinitiveClientRejection = !missingManager &&
                                    !notInstalled &&
                                    (failure as? HubFailure)?.status?.let { st -> st in 400..499 && st != 408 } == true
                                if (isDefinitiveClientRejection || reinstalledOrUpgradedSinceDispatch) {
                                    definitiveRejectedUninstallSeqs.addLast(seq)
                                    while (definitiveRejectedUninstallSeqs.size > 16) definitiveRejectedUninstallSeqs.removeFirst()
                                }
                                // R65-P2-2 / R68-P2-1 / R69-P2-1: Mark non-definitive, non-superseded HTTP 404 or
                                // retryable 5xx/transport exits so delayed verification GET 404 for this exact
                                // sequence can reconcile failure feedback and publish verified cleanup warnings
                                // even after prompt dismissal!
                                if (!wasWsObservedUninstall && !missingManager && !isDefinitiveClientRejection && !reinstalledOrUpgradedSinceDispatch) {
                                    unverifiedEndedUninstallSeqs.addLast(seq)
                                    while (unverifiedEndedUninstallSeqs.size > 16) unverifiedEndedUninstallSeqs.removeFirst()
                                }
                                val showWsSuccess = wasWsObservedUninstall && !reinstalledOrUpgradedSinceDispatch
                                // R61-P2-9: Only record ambiguous completed-uninstall evidence AFTER actual wire
                                // dispatch AND only on genuinely ambiguous transport/timeout/5xx outcomes — NEVER on
                                // definitive 4xx rejections (e.g. 400/401/403/404/409/422) or pre-dispatch failures!
                                val isAmbiguousServerOrTransportFailure = wasDispatchedOnWire &&
                                    !wasWsObservedUninstall &&
                                    !missingManager &&
                                    !notInstalled &&
                                    when (failure) {
                                        is HubFailure -> {
                                            val st = failure.status
                                            st == null || st == 408 || st >= 500
                                        }
                                        else -> true
                                    }
                                if (isAmbiguousServerOrTransportFailure) {
                                    val ambiguousPrimaryIds = resolvedPrimaryIdsForCancel + resolveUninstallPrimaryIdsLocked(
                                        prompt = prompt,
                                        dispatchTargetOwner = dispatchTargetOwner,
                                        currentDefaultOwner = currentDefaultOwner,
                                    )
                                    recordCompletedLocalUninstallLocked(
                                        owner = dispatchTargetOwner,
                                        removedIds = ambiguousPrimaryIds.ifEmpty { listOf(prompt.extensionId) },
                                        startNonUninstallEpoch = startNonUninstallEpoch,
                                        completedObsSeq = nextPositiveObsSeqLocked(hubGen),
                                    )
                                }
                                state.update { current ->
                                    // R58-F1: Retain the confirm-time enriched `prompt` (plus any mid-flight catalog
                                    // additions) on ordinary retryable failures so confirmed rename evidence is never lost!
                                    val liveCurPrompt = current.extensionMarkets.uninstallPrompt
                                        ?.takeIf { it.promptToken == prompt.promptToken }
                                    val retainedPrompt = if (liveCurPrompt != null && liveCurPrompt.knownDestinationIds.isNotEmpty()) {
                                        val mergedDests = prompt.knownDestinationIds + liveCurPrompt.knownDestinationIds
                                        prompt.copy(
                                            catalogDestinationId = prompt.catalogDestinationId ?: liveCurPrompt.catalogDestinationId,
                                            knownDestinationIds = mergedDests,
                                        )
                                    } else {
                                        prompt
                                    }
                                    val nextFailureFeedback = when {
                                        showWsSuccess && wsObservedWarnings.isEmpty() ->
                                            SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.Uninstalled)
                                        showWsSuccess -> null
                                        else -> SpatialMarketFeedback(
                                            noticeKind = when {
                                                missingManager -> SpatialMarketNoticeKind.OwnerUnresolved
                                                notInstalled -> SpatialMarketNoticeKind.TargetExtensionNotInstalled
                                                else -> null
                                            },
                                            detail = if (missingManager || notInstalled) null else SpatialExtensionMarketsModel.redactError(failure, current.selectedLanguageTag),
                                            isError = true,
                                        )
                                    }
                                    uninstallFailureFeedbackOwner = if (!showWsSuccess && nextFailureFeedback != null) {
                                        seq to nextFailureFeedback
                                    } else {
                                        null
                                    }
                                    current.copy(
                                        extensionMarkets = current.extensionMarkets.copy(
                                            uninstalling = false,
                                            uninstallPrompt = if (notInstalled || missingManager || supersededSinceDispatch) {
                                                null
                                            } else {
                                                retainedPrompt
                                            },
                                            removalWarnings = if (showWsSuccess && wsObservedWarnings.isNotEmpty()) {
                                                SpatialRemovalWarningsNotice(retainedPrompt.extensionName, wsObservedWarnings)
                                            } else {
                                                current.extensionMarkets.removalWarnings
                                            },
                                            feedback = nextFailureFeedback,
                                        ),
                                    )
                                }
                            }
                        }
                    }
                }
                if (removedOk || partialRemoved) {
                    onExtensionsChanged(hubGen)
                    if (shouldRefreshCatalog) {
                        refreshCatalog(forceRefresh = false, debounce = false, expectedHubGen = hubGen)
                    }
                }
            } finally {
                synchronized(hubStorageLock) {
                    // R62 / R72-P2-2 / R72-P2-3 / R72-P2-4: Snapshot per-seq tracking, record any
                    // already-verified positive presence observations from completed probes, resolve
                    // primary canonical IDs, and record completed-local-uninstall ordering evidence
                    // BEFORE `cleanupUninstallSeqTrackingLocked(seq)` prunes `ownerNonUninstallMarks`!
                    val canceledWsObserved = seq in wsObservedUninstallSeqs
                    val canceledWsWarnings = wsObservedUninstallWarningsBySeq[seq].orEmpty()
                    val wasDispatchedBeforeFinally = uninstallDispatchedSeq == seq
                    val matchingActiveUninstall = currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        uninstallSeq == seq
                    val currentDefaultAtFinally = resolveConcreteDefaultOwnerLocked(hubGen, isDemo = false)
                    val primaryIdsAtFinally = resolveUninstallPrimaryIdsLocked(
                        prompt = prompt,
                        dispatchTargetOwner = dispatchTargetOwner,
                        currentDefaultOwner = currentDefaultAtFinally,
                    )
                    val effectivePrimaryIdsAtFinally = resolvedPrimaryIdsForCancel + primaryIdsAtFinally
                    val verifiedPresentIdsAtFinally = verifiedPresentByProbe.mapTo(HashSet()) { it.first }
                    val targetConfirmedPresentAtFinally = effectivePrimaryIdsAtFinally.isNotEmpty() &&
                        effectivePrimaryIdsAtFinally.any { id ->
                            wasNonUninstallCompletedSinceLocked(dispatchTargetOwner, id, startNonUninstallEpoch) ||
                                id in verifiedPresentIdsAtFinally
                        }
                    val targetSupersededAtFinally = (seq in supersededUninstallSeqs) ||
                        wasUninstallPromptSupersededSinceLocked(
                            prompt = prompt,
                            dispatchTargetOwner = dispatchTargetOwner,
                            sinceEpoch = startNonUninstallEpoch,
                            currentDefaultOwner = currentDefaultAtFinally,
                            includePackMemberDrift = false,
                        ) ||
                        targetConfirmedPresentAtFinally
                    val canceledWasSuperseded = canceledWsObserved && targetSupersededAtFinally
                    // R62-P2-4: If HTTP DELETE is canceled AFTER matching WS uninstall Succeeded (with OR without
                    // cleanup warnings), clear the completed uninstall prompt and publish any non-superseded warnings!
                    val wsCompletedNonSuperseded = canceledWsObserved &&
                        !canceledWasSuperseded &&
                        currentGenLocked() == hubGen &&
                        !isDemoLocked()
                    val shouldPublishCanceledWsWarnings = wsCompletedNonSuperseded && canceledWsWarnings.isNotEmpty()
                    val commitCanceledDefinitiveSuccess = matchingActiveUninstall && !committedHttpState && definitiveRemovalForCancel != null
                    val commitCanceledDefinitivePartial = matchingActiveUninstall && !committedHttpState && definitivePartialForCancel != null
                    if (commitCanceledDefinitiveSuccess || commitCanceledDefinitivePartial) {
                        reconcileAfterProbeCancel = true
                        // R71-P2-3 / R72-P2-3 / R72-P2-4: Retain bounded one-shot completed-uninstall evidence
                        // (including resolved canonical IDs!) BEFORE `cleanupUninstallSeqTrackingLocked(seq)`
                        // prunes `ownerNonUninstallMarks`, so an intervening bundled reinstall observed via
                        // listing keeps its ordering evidence intact across parent-job probe cancellation!
                        if (wasDispatchedBeforeFinally && !canceledWsObserved) {
                            val canceledCompletedIds = when {
                                definitiveRemovalForCancel != null ->
                                    (effectivePrimaryIdsAtFinally + definitiveRemovalForCancel.removedMembers.orEmpty())
                                        .mapNotNull { it.trim().takeIf(String::isNotEmpty) }
                                        .distinct()
                                definitivePartialForCancel != null ->
                                    definitivePartialForCancel.removed
                                        .mapNotNull { it.trim().takeIf(String::isNotEmpty) }
                                        .distinct()
                                else -> emptyList()
                            }
                            if (canceledCompletedIds.isNotEmpty()) {
                                recordCompletedLocalUninstallLocked(
                                    owner = dispatchTargetOwner,
                                    removedIds = canceledCompletedIds,
                                    startNonUninstallEpoch = startNonUninstallEpoch,
                                    completedObsSeq = nextPositiveObsSeqLocked(hubGen),
                                )
                            }
                        }
                    }
                    cleanupUninstallSeqTrackingLocked(seq)
                    if (uninstallCanceledByConcreteSeq == seq) {
                        uninstallCanceledByConcreteSeq = 0L
                        reloadAfterConcreteCancel = currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                    if (matchingActiveUninstall) {
                        if (targetSupersededAtFinally || (handledHttpOutcome && wasDispatchedBeforeFinally)) {
                            // R69-P2-1 / R69-P2-2: Record definitive outcomes canceled during post-DELETE probes
                            // AND superseded targets (including rename destinations) so delayed ambiguous GET 404
                            // can never attach obsolete warnings!
                            if (seq !in definitiveRejectedUninstallSeqs) {
                                definitiveRejectedUninstallSeqs.addLast(seq)
                                while (definitiveRejectedUninstallSeqs.size > 16) definitiveRejectedUninstallSeqs.removeFirst()
                            }
                        } else if (!handledHttpOutcome && !wsCompletedNonSuperseded && wasDispatchedBeforeFinally) {
                            unverifiedEndedUninstallSeqs.addLast(seq)
                            while (unverifiedEndedUninstallSeqs.size > 16) unverifiedEndedUninstallSeqs.removeFirst()
                        }
                        if (uninstallDispatchedSeq == seq) uninstallDispatchedSeq = 0L
                        uninstallJob = null
                        uninstallRequireLegacy = false
                    }
                    if (commitCanceledDefinitiveSuccess ||
                        commitCanceledDefinitivePartial ||
                        wsCompletedNonSuperseded ||
                        (matchingActiveUninstall && state.value.extensionMarkets.uninstalling)
                    ) {
                        // R71-P2-2: Mirror normal HTTP 200 fallback to genuine, non-superseded WS cleanup warnings
                        // when parent-job cancellation interrupts an optional post-DELETE probe after warning-less HTTP 200!
                        val effectiveHttpSuccessWarnings = definitiveRemovalForCancel?.warnings
                            .orEmpty()
                            .filter(String::isNotBlank)
                            .ifEmpty { if (wsCompletedNonSuperseded) canceledWsWarnings else emptyList() }
                        state.update { current ->
                            val clearCompletedPrompt = (commitCanceledDefinitiveSuccess || commitCanceledDefinitivePartial) || (
                                wsCompletedNonSuperseded &&
                                    current.extensionMarkets.uninstallPrompt?.promptToken == prompt.promptToken
                                )
                            current.copy(
                                extensionMarkets = current.extensionMarkets.copy(
                                    uninstalling = if (matchingActiveUninstall || clearCompletedPrompt) false else current.extensionMarkets.uninstalling,
                                    uninstallPrompt = if (clearCompletedPrompt) null else current.extensionMarkets.uninstallPrompt,
                                    partialUninstall = if (commitCanceledDefinitivePartial) {
                                        val pf = definitivePartialForCancel
                                        SpatialPartialUninstallReport(
                                            extensionName = prompt.extensionName,
                                            removed = pf.removed,
                                            failed = pf.failed,
                                            remaining = pf.remaining,
                                        )
                                    } else {
                                        current.extensionMarkets.partialUninstall
                                    },
                                    removalWarnings = when {
                                        commitCanceledDefinitiveSuccess && effectiveHttpSuccessWarnings.isNotEmpty() && !targetSupersededAtFinally ->
                                            SpatialRemovalWarningsNotice(prompt.extensionName, effectiveHttpSuccessWarnings)
                                        commitCanceledDefinitiveSuccess || commitCanceledDefinitivePartial ->
                                            current.extensionMarkets.removalWarnings
                                        shouldPublishCanceledWsWarnings ->
                                            SpatialRemovalWarningsNotice(prompt.extensionName, canceledWsWarnings)
                                        else -> current.extensionMarkets.removalWarnings
                                    },
                                    feedback = when {
                                        commitCanceledDefinitiveSuccess && effectiveHttpSuccessWarnings.isEmpty() && !targetSupersededAtFinally ->
                                            SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.Uninstalled)
                                        commitCanceledDefinitiveSuccess || commitCanceledDefinitivePartial ->
                                            null
                                        clearCompletedPrompt && !shouldPublishCanceledWsWarnings ->
                                            SpatialMarketFeedback(noticeKind = SpatialMarketNoticeKind.Uninstalled)
                                        else -> current.extensionMarkets.feedback
                                    },
                                ),
                            )
                        }
                    }
                }
                if (reconcileAfterProbeCancel) {
                    onExtensionsChanged(hubGen)
                }
                if (reloadAfterConcreteCancel) {
                    refreshCatalog(forceRefresh = true, expectedHubGen = hubGen)
                }
            }
        }
        var shouldStart = false
        synchronized(hubStorageLock) {
            if (currentGenLocked() == hubGen &&
                activeLiveConnectionLocked() === connection &&
                uninstallSeq == seq &&
                !job.isCompleted &&
                !job.isCancelled
            ) {
                // R61-P2-10 / R62-P2-5: Register active start mark ONLY while `job` is live and attach completion
                // cleanup AFTER registration so a canceled scope/lazy job can never orphan entries or leave
                // `uninstalling = true` stuck!
                activeLocalUninstallStartBySeq[seq] = startNonUninstallEpoch to nextPositiveObsSeqLocked(hubGen)
                uninstallJob = job
                shouldStart = true
            } else {
                cleanupUninstallSeqTrackingLocked(seq)
                if (currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection && uninstallSeq == seq) {
                    uninstallJob = null
                    uninstallRequireLegacy = false
                    if (state.value.extensionMarkets.uninstalling) {
                        state.update { current ->
                            current.copy(extensionMarkets = current.extensionMarkets.copy(uninstalling = false))
                        }
                    }
                }
                job.cancel()
            }
        }
        if (shouldStart) {
            fun cleanupCanceledLazyStartLocked() {
                cleanupUninstallSeqTrackingLocked(seq)
                if (uninstallJob === job) {
                    uninstallJob = null
                    uninstallRequireLegacy = false
                    if (currentGenLocked() == hubGen &&
                        activeLiveConnectionLocked() === connection &&
                        uninstallSeq == seq &&
                        state.value.extensionMarkets.uninstalling
                    ) {
                        state.update { current ->
                            current.copy(extensionMarkets = current.extensionMarkets.copy(uninstalling = false))
                        }
                    }
                }
            }
            job.invokeOnCompletion {
                synchronized(hubStorageLock) { cleanupCanceledLazyStartLocked() }
            }
            if (!job.start() && job.isCompleted) {
                synchronized(hubStorageLock) { cleanupCanceledLazyStartLocked() }
            }
        }
    }

    /**
     * R56-P1-2: Executes live concrete AND legacy `DELETE /api/v1/extensions/<id>/-/` atomically bound to
     * [expectedRoute] and ready [expectedSocketGen], launching `connection.request(..., expectedRoute = route)`
     * UNDISPATCHED inside `hubStorageLock` right alongside marking `uninstallDispatchedSeq = uninstallSeqToMark`!
     * Rejects unavailable/degraded routes BEFORE marking dispatch and preserves Core's mesh `owner.token`, subpath
     * `base.hubUrl`, and 401/Incompatible handling via `OkHttpHubConnection.request`.
     */
    private suspend fun executeAtomicUninstallHttp(
        hubGen: Long,
        connection: OkHttpHubConnection,
        expectedRoute: persona.core.hub.HubRoute?,
        expectedSocketGen: Long?,
        extensionId: String,
        targetOwner: String?,
        queryParams: List<Pair<String, String>>,
        uninstallSeqToMark: Long,
        beforeEnqueueLocked: () -> Boolean,
    ): String {
        require(ExtensionIdRegex.matches(extensionId)) { "Invalid extension id" }
        val route = expectedRoute
        val socketGen = expectedSocketGen
        if (route == null || socketGen == null) {
            onBeforeUninstallEnqueueForTest?.invoke()
            val allowed = synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) {
                    throw CancellationException("Hub connection superseded")
                }
                beforeEnqueueLocked()
            }
            if (!allowed) throw LegacyMarketDispatchAbortedException()
            throw HubFailure(HubError.NoNetwork)
        }
        val encodedUrl = HttpUrl.Builder()
            .scheme("https")
            .host("example.com")
            .addPathSegment("api")
            .addPathSegment("v1")
            .addPathSegment("extensions")
            .addPathSegment(extensionId)
            .addPathSegment("-")
            .addPathSegment("")
            .apply { queryParams.forEach { (k, v) -> addQueryParameter(k, v) } }
            .build()
        val fullPath = encodedUrl.encodedPath + (encodedUrl.encodedQuery?.let { "?$it" } ?: "")
        return coroutineScope {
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
                onBeforeUninstallEnqueueForTest?.invoke()
                val outcome = synchronized(hubStorageLock) {
                    when {
                        currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection -> -1
                        !beforeEnqueueLocked() -> 0
                        retiredBySocket.get() ||
                            !requestParent.isActive ||
                            connection.route.value !== route ||
                            connection.currentHello.value?.generation != socketGen ||
                            readySocketGen != socketGen ||
                            connection.state.value != persona.core.contracts.api.ConnectionState.Online -> -2
                        else -> {
                            uninstallDispatchedSeq = uninstallSeqToMark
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
                                        method = "DELETE",
                                        expectedRoute = route,
                                    )
                                } catch (failure: HubFailure) {
                                    throw mapLegacyExtensionRejection(failure) ?: failure
                                }
                            }
                            1
                        }
                    }
                }
                when (outcome) {
                    -1 -> throw CancellationException("Hub connection superseded")
                    0 -> throw LegacyMarketDispatchAbortedException()
                    -2 -> throw HubFailure(HubError.NoNetwork)
                }
                val activeDeferred = deferred ?: throw HubFailure(HubError.NoNetwork)
                val response = try {
                    activeDeferred.await()
                } catch (ce: CancellationException) {
                    if (retiredBySocket.get() && currentCoroutineContext().isActive) {
                        throw HubFailure(HubError.NoNetwork)
                    }
                    throw ce
                }
                response.use { res ->
                    val currentOk = synchronized(hubStorageLock) {
                        currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                    if (!currentOk) throw CancellationException("Hub connection superseded")
                    res.body?.string().orEmpty()
                }
            } finally {
                watchRoute.cancel()
                watchHello.cancel()
                watchState.cancel()
                requestParent.cancel()
            }
        }
    }

    /**
     * R60-P1-3: Binds live concrete-owner preview confirmation (`agree` / `install` / `upgrade`) to the ready route &
     * socket via `OkHttpHubConnection.request(..., expectedRoute = route)` inside [hubStorageLock], preserving mesh
     * `owner.token`, subpath `base.hubUrl`, and 401/Incompatible handling while preventing any stale-consent race!
     */
    private suspend fun executeAtomicConfirmHttp(
        hubGen: Long,
        connection: OkHttpHubConnection,
        expectedRoute: persona.core.hub.HubRoute?,
        expectedSocketGen: Long?,
        pathSegments: List<String>,
        body: JsonObject,
        targetOwner: String?,
        beforeEnqueueLocked: () -> Boolean,
    ): String {
        val route = expectedRoute
        val socketGen = expectedSocketGen
        if (route == null || socketGen == null) {
            onBeforeConfirmEnqueueForTest?.invoke()
            val allowed = synchronized(hubStorageLock) {
                if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) {
                    throw CancellationException("Hub connection superseded")
                }
                beforeEnqueueLocked()
            }
            if (!allowed) throw LegacyMarketDispatchAbortedException()
            throw HubFailure(HubError.NoNetwork)
        }
        val encodedUrl = HttpUrl.Builder()
            .scheme("https")
            .host("example.com")
            .apply { pathSegments.forEach(::addPathSegment) }
            .build()
        val fullPath = encodedUrl.encodedPath
        val reqBody = body.toString().toRequestBody("application/json; charset=utf-8".toMediaType())
        return coroutineScope {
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
                onBeforeConfirmEnqueueForTest?.invoke()
                val outcome = synchronized(hubStorageLock) {
                    when {
                        currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection -> -1
                        !beforeEnqueueLocked() -> 0
                        retiredBySocket.get() ||
                            !requestParent.isActive ||
                            connection.route.value !== route ||
                            connection.currentHello.value?.generation != socketGen ||
                            readySocketGen != socketGen ||
                            connection.state.value != persona.core.contracts.api.ConnectionState.Online -> -2
                        else -> {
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
                                        method = "POST",
                                        body = reqBody,
                                        expectedRoute = route,
                                    )
                                } catch (failure: HubFailure) {
                                    throw mapLegacyExtensionRejection(failure) ?: failure
                                }
                            }
                            1
                        }
                    }
                }
                when (outcome) {
                    -1 -> throw CancellationException("Hub connection superseded")
                    0 -> throw LegacyMarketDispatchAbortedException()
                    -2 -> throw HubFailure(HubError.NoNetwork)
                }
                val activeDeferred = deferred ?: throw HubFailure(HubError.NoNetwork)
                val response = try {
                    activeDeferred.await()
                } catch (ce: CancellationException) {
                    if (retiredBySocket.get() && currentCoroutineContext().isActive) {
                        throw HubFailure(HubError.NoNetwork)
                    }
                    throw ce
                }
                response.use { res ->
                    val currentOk = synchronized(hubStorageLock) {
                        currentGenLocked() == hubGen && activeLiveConnectionLocked() === connection
                    }
                    if (!currentOk) throw CancellationException("Hub connection superseded")
                    res.body?.string().orEmpty()
                }
            } finally {
                watchRoute.cancel()
                watchHello.cancel()
                watchState.cancel()
                requestParent.cancel()
            }
        }
    }

    /**
     * R60-P1-3: Binds concrete-owner / fake-API preview confirmation request initiation to final consent validation
     * atomically inside [hubStorageLock] via `CoroutineStart.UNDISPATCHED` so no concurrent preview replacement can
     * interleave between validation and API invocation!
     */
    private suspend fun <T> executeAtomicConfirmApiCall(
        hubGen: Long,
        connection: OkHttpHubConnection?,
        seq: Long,
        dispatchTargetOwner: String?,
        beforeConfirmLocked: () -> Boolean,
        apiCall: suspend () -> T,
    ): T = coroutineScope {
        val requestParent = SupervisorJob(coroutineContext.job)
        var deferred: Deferred<T>? = null
        try {
            onBeforeConfirmEnqueueForTest?.invoke()
            val outcome = synchronized(hubStorageLock) {
                when {
                    currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection || previewOpSeq != seq -> -1
                    !beforeConfirmLocked() -> 0
                    else -> {
                        deferred = async(
                            context = requestParent + requestManagerContext(dispatchTargetOwner),
                            start = CoroutineStart.UNDISPATCHED,
                        ) {
                            currentCoroutineContext().ensureActive()
                            apiCall()
                        }
                        1
                    }
                }
            }
            when (outcome) {
                -1 -> throw CancellationException("Hub connection superseded")
                0 -> throw LegacyMarketDispatchAbortedException()
            }
            (deferred ?: throw LegacyMarketDispatchAbortedException()).await()
        } finally {
            requestParent.cancel()
        }
    }

    @OptIn(ExperimentalCoroutinesApi::class)
    private suspend fun executeAtomicLegacyHttp(
        hubGen: Long,
        connection: OkHttpHubConnection,
        spec: LegacyHttpSpec,
        beforeEnqueueLocked: () -> Boolean,
        targetOwner: String? = null,
        beforeEnqueueTestHook: (() -> Unit)? = null,
    ): String {
        val (baseUrl, token) = synchronized(hubStorageLock) {
            if (currentGenLocked() != hubGen || activeLiveConnectionLocked() !== connection) {
                throw CancellationException("Hub connection superseded")
            }
            (connection.route.value?.endpoint?.url ?: activeHubUrlLocked()) to activeTokenLocked()?.takeIf(String::isNotBlank)
        }
        val root = baseUrl?.trimEnd('/')?.toHttpUrlOrNull() ?: throw HubFailure(HubError.NoNetwork)
        val bearer = token ?: throw HubFailure(HubError.NoNetwork)
        val urlBuilder = root.newBuilder()
        spec.pathSegments.forEach(urlBuilder::addPathSegment)
        spec.queryParams.forEach { (k, v) -> urlBuilder.addQueryParameter(k, v) }
        val reqBody = spec.body?.toString()?.toRequestBody("application/json; charset=utf-8".toMediaType())
        val reqBuilder = Request.Builder()
            .url(urlBuilder.build())
            .header("Authorization", "Bearer $bearer")
            .header("Accept", "application/json")
            .method(spec.method, reqBody)
        targetOwner?.trim()?.takeIf(String::isNotEmpty)?.let { mgr ->
            reqBuilder.header("X-Persona-Manager", mgr)
        }
        val req = reqBuilder.build()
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
        beforeEnqueueTestHook?.invoke()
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
        if (outcome == 0) throw LegacyMarketDispatchAbortedException()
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
                val failure = HubFailure.from(res)
                throw mapLegacyExtensionRejection(failure) ?: failure
            }
            res.body?.string().orEmpty()
        }
    }

    private fun mapLegacyExtensionRejection(failure: HubFailure): Exception? = when {
        failure.status == 409 && failure.code == "has_dependents" -> {
            val list = runCatching {
                (JsonCodec.parseToJsonElement(failure.body.orEmpty()) as? JsonObject)?.get("dependents") as? JsonArray
            }.getOrNull()
            ExtensionHasDependents(
                list?.let { runCatching { JsonCodec.decodeFromJsonElement(ListSerializer(ExtensionDependent.serializer()), it) }.getOrNull() }.orEmpty(),
                failure.message,
            )
        }
        failure.status == 409 && failure.code == "partial_uninstall" -> {
            val body = runCatching { JsonCodec.parseToJsonElement(failure.body.orEmpty()) as? JsonObject }.getOrNull()
            fun ids(key: String) = (body?.get(key) as? JsonArray)?.mapNotNull { (it as? JsonPrimitive)?.contentOrNull }.orEmpty()
            val failed = (body?.get("failed_members") as? JsonArray)?.let {
                runCatching { JsonCodec.decodeFromJsonElement(ListSerializer(ExtensionFailedMember.serializer()), it) }.getOrNull()
            }.orEmpty()
            ExtensionPartialUninstall(ids("removed_members"), failed, ids("remaining_members"), failure.message)
        }
        else -> null
    }

    private fun agreedPreviewJson(preview: ExtensionPreview): JsonObject = buildJsonObject {
        require(preview.dependenciesReady) { "Unresolved extension dependencies" }
        put("preview_id", preview.previewId)
        put("permissions_digest", preview.permissionsDigest)
        if (preview.bundle.isNotEmpty()) {
            put(
                "bundle",
                JsonArray(
                    preview.bundle.map { p ->
                        buildJsonObject {
                            put("preview_id", p.previewId)
                            put("permissions_digest", p.permissionsDigest)
                        }
                    },
                ),
            )
        }
    }

    private fun decodeAcceptedOperation(body: String): ExtensionOperation = try {
        val op = (JsonCodec.parseToJsonElement(body) as? JsonObject)?.get("operation")
            ?: throw HubFailure(HubError.Protocol)
        JsonCodec.decodeFromJsonElement(ExtensionOperation.serializer(), op)
    } catch (e: SerializationException) {
        throw HubFailure(HubError.Protocol, cause = e)
    } catch (e: IllegalArgumentException) {
        throw HubFailure(HubError.Protocol, cause = e)
    }

    private fun decodePreview(body: String): ExtensionPreview = try {
        JsonCodec.decodeFromJsonElement(ExtensionPreview.serializer(), JsonCodec.parseToJsonElement(body))
    } catch (e: SerializationException) {
        throw HubFailure(HubError.Protocol, cause = e)
    } catch (e: IllegalArgumentException) {
        throw HubFailure(HubError.Protocol, cause = e)
    }

    private fun decodeExtensionDetail(body: String): ExtensionDetail = try {
        ExtensionDetail.decode(JsonCodec.parseToJsonElement(body))
    } catch (e: SerializationException) {
        throw HubFailure(HubError.Protocol, cause = e)
    } catch (e: IllegalArgumentException) {
        throw HubFailure(HubError.Protocol, cause = e)
    }

    // ---- Internal Helpers (caller MUST hold hubStorageLock) ----

    private fun ensureDemoMarketsLocked(): MutableList<ExtensionMarket> {
        if (demoMarkets.isEmpty()) {
            demoMarkets += SpatialExtensionMarketsModel.demoMarkets()
        }
        return demoMarkets
    }

    private fun buildDemoCatalogLocked(
        query: String,
        marketId: String?,
        overrideExtensions: List<HubExtension>? = null,
    ): ExtensionCatalog {
        val markets = ensureDemoMarketsLocked().toList()
        val installedById = (overrideExtensions ?: state.value.hubParity.extensions).associateBy { it.id }
        val allItems = SpatialExtensionMarketsModel.demoCatalogExtensions(installedById)
            .filter { item -> markets.any { it.id == item.market } }
        val filtered = allItems.filter { item ->
            val matchMarket = marketId.isNullOrBlank() || item.market == marketId
            val matchQuery = query.isBlank() ||
                item.name.contains(query, ignoreCase = true) ||
                item.id.contains(query, ignoreCase = true) ||
                item.description.orEmpty().contains(query, ignoreCase = true) ||
                item.tags.orEmpty().any { it.contains(query, ignoreCase = true) }
            matchMarket && matchQuery
        }
        return ExtensionCatalog(markets = markets, extensions = filtered, platform = "linux-arm64")
    }

    private fun applyDemoInstallOrUpgradeLocked(preview: ExtensionPreview, upgradeOf: String?): String? {
        val manifest = preview.manifest
        val id = upgradeOf ?: manifest?.id?.takeIf(String::isNotBlank) ?: return null
        val existing = state.value.hubParity.extensions.firstOrNull { it.id == id }
        val nextExt = if (existing != null) {
            existing.copy(
                version = manifest?.version ?: existing.version,
                status = if (existing.status == "disabled") "disabled" else "running",
                upgrade = null,
            )
        } else {
            HubExtension(
                id = id,
                name = manifest?.name?.ifBlank { null } ?: id,
                kind = "connectors",
                status = "running",
                version = manifest?.version ?: "1.0.0",
                source = "installed",
                enabled = true,
                description = manifest?.description,
                autoUpgrade = true,
                market = preview.market ?: "official",
            )
        }
        val notice = if (upgradeOf != null || preview.upgrade) {
            SpatialMarketNoticeKind.Upgraded
        } else {
            SpatialMarketNoticeKind.Installed
        }
        state.update { current ->
            val updatedList = if (current.hubParity.extensions.any { it.id == id }) {
                current.hubParity.extensions.map { if (it.id == id) nextExt else it }
            } else {
                current.hubParity.extensions + nextExt
            }
            val nextCatalog = buildDemoCatalogLocked(
                current.extensionMarkets.searchQuery.trim(),
                current.extensionMarkets.selectedMarketId,
                overrideExtensions = updatedList,
            )
            current.copy(
                hubParity = current.hubParity.copy(extensions = updatedList),
                extensionMarkets = current.extensionMarkets.copy(
                    catalog = nextCatalog,
                    committingPreview = false,
                    activePreview = null,
                    previewConsentToken = 0L,
                    activeOperation = null,
                    activeOperationOwner = null,
                    previewTargetMarket = null,
                    previewTargetId = null,
                    previewUpgradeOf = null,
                    previewTargetOwner = null,
                    feedback = SpatialMarketFeedback(noticeKind = notice),
                ),
            )
        }
        return id
    }

    private fun upsertExtensionInParity(
        parity: HubParitySnapshot,
        ext: HubExtension,
        targetOwner: String? = null,
        currentDefaultOwner: String? = null,
        replacedAliasId: String? = null,
    ): HubParitySnapshot {
        if (ext.id.isBlank()) return parity
        // R37-P2-7 / R46-P2-8: Scope parity upsert strictly to the owning manager so installing/upgrading extension X
        // on manager A never replaces manager B's row, while dropping any replaced pre-rename alias on the same owner!
        val effectiveOwner = SpatialAssistantGovernanceModel.normalizeManager(ext.manager) ?: targetOwner
        val stamped = if (ext.manager.isNullOrBlank() && effectiveOwner != null) ext.copy(manager = effectiveOwner) else ext
        val list = if (!replacedAliasId.isNullOrBlank() && replacedAliasId != stamped.id) {
            parity.extensions.filterNot { existing ->
                existing.id == replacedAliasId && extensionMatchesOwner(existing.manager, effectiveOwner, currentDefaultOwner)
            }
        } else {
            parity.extensions
        }
        var replaced = false
        val next = list.map { existing ->
            if (!replaced && existing.id == stamped.id && extensionMatchesOwner(existing.manager, effectiveOwner, currentDefaultOwner)) {
                replaced = true
                stamped
            } else {
                existing
            }
        }
        return parity.copy(extensions = if (replaced) next else list + stamped)
    }

    private fun isNoManagerError(err: Throwable): Boolean {
        val hf = err as? HubFailure ?: return false
        return hf.status == 404 && hf.code.equals("no_manager", ignoreCase = true)
    }

    private fun isRouteUnsupported(err: Throwable): Boolean {
        if (err is UnsupportedOperationException) return true
        val hf = err as? HubFailure ?: return false
        // R41-P2-6: HTTP 404 `no_manager` indicates missing routing ownership (`hub/ownership.go:607-617`),
        // NEVER unsupported Market functionality!
        if (hf.status == 404 && hf.code.equals("no_manager", ignoreCase = true)) return false
        return hf.status == 404 || hf.status == 405 || hf.status == 501
    }

    companion object {
        private const val MAX_OP_POLLS = 240
        private const val MAX_OWNER_NON_UNINSTALL_MARKS = 128
        private const val COMPLETED_LOCAL_UNINSTALL_TTL_MS = 30_000L
        private val ExtensionIdRegex = Regex("[A-Za-z0-9_-]{1,64}")
    }
}
