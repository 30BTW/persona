package persona.core.data

import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.Serializable
import persona.core.contracts.Hello
import persona.core.contracts.NavigationEvent
import persona.core.contracts.api.HubConnection
import persona.core.contracts.api.NavigationFetchResult
import persona.core.contracts.api.NavigationPreferencesApi
import persona.core.contracts.api.NavigationRecord
import persona.core.contracts.api.NavigationSaveResult
import persona.core.contracts.api.NavigationSyncStatus
import persona.core.contracts.api.SidebarNavigationState
import persona.core.contracts.api.SidebarNavigationStore
import persona.core.contracts.api.SidebarPrefs
import persona.core.contracts.api.canEditSidebarVisibility
import persona.core.contracts.api.canEditSidebarVisibilityV2
import persona.core.contracts.api.canOmitSidebarPage
import persona.core.contracts.api.canonicalSidebarPageKey
import persona.core.contracts.api.normalizedSidebarPageKeys
import java.util.concurrent.atomic.AtomicLong

@Serializable
private data class CachedSidebarNavigation(
    val prefs: SidebarPrefs = SidebarPrefs.Empty,
    val sidebarOmitted: List<String> = emptyList(),
    val sidebarEnabled: List<String> = emptyList(),
    val pendingUpload: Boolean = false,
    val locallyHidden: List<String> = emptyList(),
)

/**
 * Hub-backed and locally cached sidebar navigation preferences (`GET`/`PUT /api/v1/navigation` + live `navigation`
 * WebSocket events). Restores cached preferences immediately for offline/cold-start rendering, degrades gracefully on
 * older hubs (404/405 -> local-only) and read-only devices (403 -> clear read-only notice; reverts to hub state when
 * an authoritative hub record exists, or preserves local cached prefs when the hub has no record yet).
 */
class SidebarNavigationRepository(
    private val api: NavigationPreferencesApi?,
    private val connection: HubConnection?,
    scope: CoroutineScope,
    private val snapshots: ListSnapshotStore? = null,
    initialPrefs: SidebarPrefs = SidebarPrefs.Empty,
) : SidebarNavigationStore {
    private val mutableState = MutableStateFlow(
        SidebarNavigationState(
            prefs = initialPrefs,
            syncStatus = if (api == null) NavigationSyncStatus.LocalOnly else NavigationSyncStatus.Unknown,
        ),
    )
    override val state: StateFlow<SidebarNavigationState> = mutableState.asStateFlow()

    private val lock = Mutex()
    private val editSeq = AtomicLong(0L)
    private var authoritativeRemote: SidebarPrefs? = null
    private var pendingUpload: Boolean = false

    private val restored = scope.async {
        val cached = snapshots.restore<CachedSidebarNavigation>(SNAPSHOT_KEY) ?: return@async
        pendingUpload = cached.pendingUpload
        mutableState.update {
            it.copy(
                prefs = if (editSeq.get() == 0L) cached.prefs else it.prefs,
                sidebarOmitted = normalizedSidebarPageKeys(cached.sidebarOmitted),
                sidebarEnabled = normalizedSidebarPageKeys(cached.sidebarEnabled),
                locallyHidden = normalizedSidebarPageKeys(cached.locallyHidden),
            )
        }
    }

    init {
        if (api != null) {
            scope.launch { quietly { refresh() } }
        }
        connection?.let { conn ->
            scope.launch {
                conn.currentHello.collect { session ->
                    val hello = session?.hello
                    val available = api != null && hello?.canEditSidebarVisibility() == true
                    val availableV2 = api != null && hello?.canEditSidebarVisibilityV2() == true
                    mutableState.update {
                        it.copy(
                            sidebarVisibilityAvailable = available,
                            sidebarVisibilityV2Available = availableV2,
                            // A brief disconnect removes edit permissions, but is not a protocol change.
                            legacySidebar = if (hello == null) it.legacySidebar else
                                "navigation_sidebar_visibility_v1" in hello.features &&
                                    "navigation_sidebar_visibility_v2" !in hello.features,
                        )
                    }
                }
            }
            scope.launch {
                conn.events.collect { event ->
                    when (event) {
                        is Hello -> if (event.resumed != true && api != null) quietly { refresh() }
                        is NavigationEvent -> quietly { adoptPush(event.record) }
                        else -> Unit
                    }
                }
            }
        }
    }

    override suspend fun refresh() = lock.withLock {
        restored.await()
        val remoteApi = api ?: run {
            mutableState.update { it.copy(syncStatus = NavigationSyncStatus.LocalOnly, errorMessage = null) }
            return@withLock
        }
        val helloAtStart = connection?.currentHello?.value
        val seqAtStart = editSeq.get()
        val fetched = try {
            remoteApi.readNavigation()
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            return@withLock
        }
        when (fetched) {
            NavigationFetchResult.Unsupported -> {
                authoritativeRemote = null
                pendingUpload = false
                saveCache(mutableState.value.prefs, pending = false)
                mutableState.update { it.copy(syncStatus = NavigationSyncStatus.LocalOnly, errorMessage = null) }
            }
            is NavigationFetchResult.Loaded -> {
                val latestHello = connection?.currentHello?.value
                val sameSession = helloAtStart == null || latestHello == null || latestHello.generation == helloAtStart.generation
                val v2Authoritative = sameSession && (
                    "navigation_sidebar_visibility_v2" in (latestHello?.hello?.features ?: helloAtStart?.hello?.features).orEmpty()
                )
                val nextEnabled = fetched.sidebarEnabled ?: if (v2Authoritative) emptyList() else null
                val visibilityChanged = fetched.sidebarOmitted != null || nextEnabled != null
                if (visibilityChanged) {
                    mutableState.update {
                        it.copy(
                            sidebarOmitted = fetched.sidebarOmitted ?: it.sidebarOmitted,
                            sidebarEnabled = nextEnabled ?: it.sidebarEnabled,
                        )
                    }
                }
                if (editSeq.get() != seqAtStart) {
                    if (visibilityChanged) saveCache(mutableState.value.prefs, pending = pendingUpload || mutableState.value.saving)
                    return@withLock
                }
                val remotePages = fetched.pages
                authoritativeRemote = remotePages
                // A 403 ReadOnly is this device's hub-granted role for the whole session: a later successful GET
                // (including the init refresh racing an explicit refresh, or a retry after the 403) must not downgrade
                // the status to Synced while the device still cannot write. Live pushes already keep ReadOnly sticky
                // (adoptPush); the fetch path must do the same. The hub's pages still update the shown prefs.
                val fetchStatus = if (mutableState.value.syncStatus == NavigationSyncStatus.ReadOnly) {
                    NavigationSyncStatus.ReadOnly
                } else {
                    NavigationSyncStatus.Synced
                }
                if (pendingUpload) {
                    pushLocked(remoteApi, mutableState.value.prefs, seqAtStart)
                } else if (remotePages != null) {
                    if (editSeq.get() != seqAtStart) return@withLock
                    pendingUpload = false
                    saveCache(remotePages, pending = false)
                    if (editSeq.get() != seqAtStart) return@withLock
                    mutableState.update {
                        it.copy(prefs = remotePages, syncStatus = fetchStatus, errorMessage = null)
                    }
                } else if (mutableState.value.prefs.isChosen) {
                    // Hand over local preferences once when the hub has no stored record yet (matching Web).
                    // authoritativeRemote stays null so a 403 ReadOnly keeps the device's cached prefs intact.
                    pushLocked(remoteApi, mutableState.value.prefs, seqAtStart)
                } else {
                    if (visibilityChanged) saveCache(mutableState.value.prefs, pending = false)
                    mutableState.update {
                        it.copy(syncStatus = fetchStatus, errorMessage = null)
                    }
                }
            }
        }
    }

    override suspend fun update(prefs: SidebarPrefs): Boolean {
        val seq = editSeq.incrementAndGet()
        mutableState.update { it.copy(prefs = prefs, saving = true, errorMessage = null) }
        return lock.withLock {
            restored.await()
            val remoteApi = api
            if (remoteApi == null) {
                authoritativeRemote = null
                pendingUpload = false
                saveCache(prefs, pending = false)
                mutableState.update {
                    it.copy(
                        prefs = if (editSeq.get() == seq) prefs else it.prefs,
                        syncStatus = NavigationSyncStatus.LocalOnly,
                        saving = editSeq.get() != seq,
                        errorMessage = null,
                    )
                }
                return@withLock true
            }
            // If a newer edit is already queued behind us, persist locally and let the latest edit send.
            if (editSeq.get() != seq) {
                saveCache(mutableState.value.prefs, pending = true)
                return@withLock true
            }
            pushLocked(remoteApi, prefs, seq)
        }
    }

    override suspend fun setOmitted(page: String, omitted: Boolean): Boolean = lock.withLock {
        restored.await()
        val key = canonicalSidebarPageKey(page)
        if (api == null || !canOmitSidebarPage(key) || !state.value.canEditVisibility ||
            connection?.currentHello?.value?.hello?.canEditSidebarVisibility() != true) return@withLock false
        val result = try {
            api.patchSidebarVisibility(key, omitted)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            return@withLock false
        }
        when (result) {
            is NavigationSaveResult.Saved -> {
                val keys = result.sidebarOmitted ?: return@withLock false
                acceptVisibility(sidebarOmitted = keys, sidebarEnabled = result.sidebarEnabled)
                (key in keys) == omitted
            }
            NavigationSaveResult.ReadOnly -> {
                mutableState.update { it.copy(syncStatus = NavigationSyncStatus.ReadOnly) }
                false
            }
            NavigationSaveResult.Unsupported -> {
                mutableState.update { it.copy(sidebarVisibilityAvailable = false) }
                false
            }
        }
    }

    override suspend fun setEnabled(page: String, enabled: Boolean): Boolean = lock.withLock {
        restored.await()
        val key = canonicalSidebarPageKey(page)
        if (!canOmitSidebarPage(key)) return@withLock false
        val remoteApi = api
        val currentState = state.value
        val hasRemoteV2 = remoteApi != null && currentState.canEditEnabled &&
            connection?.currentHello?.value?.hello?.canEditSidebarVisibilityV2() == true
        if (!hasRemoteV2) {
            // Read-only devices cannot mutate shared or local visibility; older hubs without v2 fall back to device-local cache.
            if (currentState.syncStatus == NavigationSyncStatus.ReadOnly ||
                connection?.currentHello?.value?.hello?.readOnly == true) return@withLock false
            val nextEnabled = if (enabled) (currentState.sidebarEnabled + key).distinct() else currentState.sidebarEnabled.filterNot { it == key }
            val hasRemoteV1 = remoteApi != null && currentState.canEditVisibility &&
                connection?.currentHello?.value?.hello?.canEditSidebarVisibility() == true
            // When restoring a built-in locally without v1 write capability (e.g. LocalOnly after hub downgrade),
            // clear any stale cached omission for this key so it does not keep masking the restored page.
            val nextOmitted = if (enabled && !hasRemoteV1 && key in currentState.sidebarOmitted) {
                currentState.sidebarOmitted.filterNot { it == key }
            } else null
            // On v1, removing a default page from an empty opt-in list cannot express a hide.
            val hidden = if (enabled) currentState.locallyHidden - key
                else normalizedSidebarPageKeys(currentState.locallyHidden + key)
            acceptVisibility(sidebarOmitted = nextOmitted, sidebarEnabled = nextEnabled, locallyHidden = hidden)
            return@withLock true
        }
        val result = try {
            remoteApi.patchSidebarEnabled(key, enabled)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            return@withLock false
        }
        when (result) {
            is NavigationSaveResult.Saved -> {
                val keys = result.sidebarEnabled ?: return@withLock false
                acceptVisibility(sidebarOmitted = result.sidebarOmitted, sidebarEnabled = keys)
                (key in keys) == enabled
            }
            NavigationSaveResult.ReadOnly -> {
                mutableState.update { it.copy(syncStatus = NavigationSyncStatus.ReadOnly) }
                false
            }
            NavigationSaveResult.Unsupported -> {
                mutableState.update { it.copy(sidebarVisibilityV2Available = false) }
                false
            }
        }
    }

    override suspend fun resetVisibility(): Boolean = lock.withLock {
        restored.await()
        val currentState = state.value
        val remoteApi = api
        val hello = connection?.currentHello?.value?.hello
        if (currentState.syncStatus == NavigationSyncStatus.ReadOnly || hello?.readOnly == true) return@withLock false
        val canPutV2 = remoteApi != null && currentState.canEditEnabled && hello?.canEditSidebarVisibilityV2() == true
        val canPutV1 = remoteApi != null && currentState.canEditVisibility && hello?.canEditSidebarVisibility() == true
        if (!canPutV2 && !canPutV1) {
            acceptVisibility(sidebarOmitted = emptyList(), sidebarEnabled = emptyList(), locallyHidden = emptyList())
            return@withLock true
        }
        val result = try {
            remoteApi.putSidebarVisibility(
                sidebarEnabled = if (canPutV2) emptyList() else null,
                sidebarOmitted = if (canPutV1) emptyList() else null,
            )
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            return@withLock false
        }
        when (result) {
            is NavigationSaveResult.Saved -> {
                val nextOmitted = result.sidebarOmitted ?: if (canPutV1) emptyList() else currentState.sidebarOmitted
                val nextEnabled = result.sidebarEnabled ?: emptyList()
                acceptVisibility(sidebarOmitted = nextOmitted, sidebarEnabled = nextEnabled, locallyHidden = emptyList())
                true
            }
            NavigationSaveResult.ReadOnly -> {
                mutableState.update { it.copy(syncStatus = NavigationSyncStatus.ReadOnly) }
                false
            }
            NavigationSaveResult.Unsupported -> {
                mutableState.update {
                    it.copy(
                        sidebarVisibilityAvailable = if (canPutV1) false else it.sidebarVisibilityAvailable,
                        sidebarVisibilityV2Available = if (canPutV2) false else it.sidebarVisibilityV2Available,
                    )
                }
                false
            }
        }
    }

    private suspend fun acceptVisibility(
        sidebarOmitted: List<String>? = null,
        sidebarEnabled: List<String>? = null,
        locallyHidden: List<String> = state.value.locallyHidden,
    ) {
        val current = state.value
        val nextOmitted = sidebarOmitted ?: current.sidebarOmitted
        val nextEnabled = sidebarEnabled ?: current.sidebarEnabled
        saveCache(
            current.prefs,
            pending = pendingUpload || current.saving,
            sidebarOmitted = nextOmitted,
            sidebarEnabled = nextEnabled,
            locallyHidden = locallyHidden,
        )
        mutableState.update {
            it.copy(sidebarOmitted = nextOmitted, sidebarEnabled = nextEnabled, locallyHidden = locallyHidden)
        }
    }

    override fun clearError() {
        mutableState.update { it.copy(errorMessage = null) }
    }

    private suspend fun adoptPush(record: NavigationRecord) = lock.withLock {
        restored.await()
        val remotePrefs = record.pages
        val omitted = record.sidebarOmitted ?: mutableState.value.sidebarOmitted
        val enabled = record.sidebarEnabled ?: mutableState.value.sidebarEnabled
        if (remotePrefs == null || pendingUpload || mutableState.value.saving) {
            if (record.sidebarOmitted != null || record.sidebarEnabled != null) {
                acceptVisibility(sidebarOmitted = record.sidebarOmitted, sidebarEnabled = record.sidebarEnabled)
            }
            return@withLock
        }
        authoritativeRemote = remotePrefs
        saveCache(remotePrefs, pending = false, sidebarOmitted = omitted, sidebarEnabled = enabled)
        mutableState.update {
            it.copy(
                prefs = remotePrefs,
                sidebarOmitted = omitted,
                sidebarEnabled = enabled,
                syncStatus = if (it.syncStatus == NavigationSyncStatus.ReadOnly) {
                    NavigationSyncStatus.ReadOnly
                } else {
                    NavigationSyncStatus.Synced
                },
                errorMessage = null,
            )
        }
    }

    private suspend fun pushLocked(
        remoteApi: NavigationPreferencesApi,
        prefs: SidebarPrefs,
        seq: Long,
    ): Boolean {
        saveCache(prefs, pending = true)
        val result = try {
            remoteApi.putSidebarPages(prefs)
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (failure: Exception) {
            pendingUpload = true
            saveCache(prefs, pending = true)
            mutableState.update {
                it.copy(
                    prefs = if (editSeq.get() == seq) prefs else it.prefs,
                    syncStatus = NavigationSyncStatus.Error,
                    saving = editSeq.get() != seq,
                    errorMessage = failure.message,
                )
            }
            return false
        }
        return when (result) {
            is NavigationSaveResult.Saved -> {
                val settled = result.pages ?: prefs
                val omitted = result.sidebarOmitted ?: mutableState.value.sidebarOmitted
                val enabled = result.sidebarEnabled ?: mutableState.value.sidebarEnabled
                authoritativeRemote = settled
                pendingUpload = false
                saveCache(settled, pending = false, sidebarOmitted = omitted, sidebarEnabled = enabled)
                mutableState.update {
                    it.copy(
                        prefs = if (editSeq.get() == seq) settled else it.prefs,
                        sidebarOmitted = omitted,
                        sidebarEnabled = enabled,
                        syncStatus = NavigationSyncStatus.Synced,
                        saving = editSeq.get() != seq,
                        errorMessage = null,
                    )
                }
                true
            }
            NavigationSaveResult.Unsupported -> {
                authoritativeRemote = null
                pendingUpload = false
                saveCache(prefs, pending = false)
                mutableState.update {
                    it.copy(
                        prefs = if (editSeq.get() == seq) prefs else it.prefs,
                        syncStatus = NavigationSyncStatus.LocalOnly,
                        saving = editSeq.get() != seq,
                        errorMessage = null,
                    )
                }
                true
            }
            NavigationSaveResult.ReadOnly -> {
                pendingUpload = false
                val authoritative = authoritativeRemote
                if (authoritative != null) {
                    saveCache(authoritative, pending = false)
                    mutableState.update {
                        it.copy(
                            prefs = authoritative,
                            syncStatus = NavigationSyncStatus.ReadOnly,
                            saving = false,
                            errorMessage = null,
                        )
                    }
                } else {
                    saveCache(prefs, pending = false)
                    mutableState.update {
                        it.copy(
                            prefs = if (editSeq.get() == seq) prefs else it.prefs,
                            syncStatus = NavigationSyncStatus.ReadOnly,
                            saving = editSeq.get() != seq,
                            errorMessage = null,
                        )
                    }
                }
                false
            }
        }
    }

    private suspend fun saveCache(
        prefs: SidebarPrefs,
        pending: Boolean,
        sidebarOmitted: List<String> = mutableState.value.sidebarOmitted,
        sidebarEnabled: List<String> = mutableState.value.sidebarEnabled,
        locallyHidden: List<String> = mutableState.value.locallyHidden,
    ) {
        snapshots.save(SNAPSHOT_KEY, CachedSidebarNavigation(prefs, sidebarOmitted, sidebarEnabled, pending, locallyHidden))
    }

    private companion object {
        const val SNAPSHOT_KEY = "sidebar-navigation"
    }
}
