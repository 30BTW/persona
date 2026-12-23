package persona.spacepro

import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.StandardTestDispatcher
import kotlinx.coroutines.test.TestScope
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.buffer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Machine
import persona.core.contracts.MachinesEvent
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.ConnectionState
import persona.core.contracts.api.HerdrState
import persona.core.contracts.api.LauncherHealth
import persona.core.contracts.api.LauncherQuota
import persona.core.contracts.api.LauncherQuotaAnswer
import persona.core.contracts.api.MachineRemoveResult
import persona.core.contracts.api.QuotaWindow
import persona.core.hub.HubError
import persona.core.hub.HubFailure
import persona.spacepro.state.RemoteScreenTarget
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialDeployPhase
import persona.spacepro.state.SpatialLauncherHealthCategory
import persona.spacepro.state.SpatialLauncherSourceKind
import persona.spacepro.state.SpatialMachineDemoStrings
import persona.spacepro.state.SpatialMachineErrorKind
import persona.spacepro.state.SpatialMachineManagementCoordinator
import persona.spacepro.state.SpatialMachineManagementModel
import persona.spacepro.state.SpatialMachineManagementState
import persona.spacepro.state.SpatialMachineManagementWire
import persona.spacepro.state.SpatialMachineNoticeKind
import persona.spacepro.state.SpatialMachineRenameValidation
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger

@OptIn(ExperimentalCoroutinesApi::class)
class SpaceProWave45MachineManagementTest {

    private suspend fun <T> timed(block: suspend () -> T): T = withTimeout(5_000L) { block() }

    private fun testMachine(
        id: String,
        name: String = "",
        online: Boolean = true,
        os: String = "darwin",
        manager: String? = null,
        deploying: Boolean = false,
        deployPhase: String? = null,
        deployError: String? = null,
        canDeploy: Boolean? = true,
    ): Machine = Machine(
        id = id,
        name = name,
        online = online,
        os = os,
        manager = manager,
        deploying = deploying,
        deployPhase = deployPhase,
        deployError = deployError,
        canDeploy = canDeploy,
    )

    private class FakeWire : SpatialMachineManagementWire {
        val reconnectCalls = CopyOnWriteArrayList<String>()
        val deployCalls = CopyOnWriteArrayList<String>()
        val renameCalls = CopyOnWriteArrayList<Pair<String, String>>()
        val removeCalls = CopyOnWriteArrayList<String>()
        val herdrCalls = CopyOnWriteArrayList<String>()
        val startHerdrCalls = CopyOnWriteArrayList<String>()
        val launchersCalls = CopyOnWriteArrayList<String>()
        val launcherQuotaCalls = CopyOnWriteArrayList<Triple<String, String, Boolean>>()
        val gatewayQuotasCallCount = AtomicInteger(0)

        var reconnectHandler: suspend (String) -> Unit = {}
        var deployHandler: suspend (String) -> Unit = {}
        var renameHandler: suspend (String, String) -> String = { _, name -> name }
        var removeHandler: suspend (String) -> MachineRemoveResult = { MachineRemoveResult(restartRequired = false) }
        var herdrHandler: suspend (String) -> HerdrState = { HerdrState(autostart = true, running = true, known = true) }
        var startHerdrHandler: suspend (String) -> HerdrState = { HerdrState(autostart = true, running = true, known = true) }
        var launchersHandler: suspend (String) -> List<AgentLauncher> = { emptyList() }
        var launcherQuotaHandler: suspend (String, String, Boolean) -> LauncherQuotaAnswer = { m, _, _ ->
            LauncherQuotaAnswer(machine = m, quota = LauncherQuota(gateway = "gw-1"))
        }
        var gatewayQuotasHandler: suspend () -> List<LauncherQuotaAnswer> = { emptyList() }

        override suspend fun reconnect(machineId: String) {
            reconnectCalls += machineId
            reconnectHandler(machineId)
        }

        override suspend fun deploy(machineId: String) {
            deployCalls += machineId
            deployHandler(machineId)
        }

        override suspend fun rename(machineId: String, name: String): String {
            renameCalls += machineId to name
            return renameHandler(machineId, name)
        }

        override suspend fun remove(machineId: String): MachineRemoveResult {
            removeCalls += machineId
            return removeHandler(machineId)
        }

        override suspend fun herdr(machineId: String): HerdrState {
            herdrCalls += machineId
            return herdrHandler(machineId)
        }

        override suspend fun startHerdr(machineId: String): HerdrState {
            startHerdrCalls += machineId
            return startHerdrHandler(machineId)
        }

        override suspend fun launchers(machineId: String): List<AgentLauncher> {
            launchersCalls += machineId
            return launchersHandler(machineId)
        }

        override suspend fun launcherQuota(machineId: String, name: String, refresh: Boolean): LauncherQuotaAnswer {
            launcherQuotaCalls += Triple(machineId, name, refresh)
            return launcherQuotaHandler(machineId, name, refresh)
        }

        override suspend fun gatewayQuotas(): List<LauncherQuotaAnswer> {
            gatewayQuotasCallCount.incrementAndGet()
            return gatewayQuotasHandler()
        }
    }

    private class Harness(
        initialState: SpatialUiState,
        val ioDispatcher: CoroutineDispatcher = Dispatchers.IO,
    ) {
        val lock = Any()
        val state = MutableStateFlow(initialState)
        val scope = TestScope(ioDispatcher as? kotlinx.coroutines.test.TestDispatcher ?: StandardTestDispatcher())
        var gen: Long = initialState.machineManagement.hubGeneration.coerceAtLeast(1L)
        var rosterAuthoritySeq: Long = 0L
        var liveConnState: ConnectionState? = null
        var liveServerFeatures: Set<String>? = null
        var liveSocketGen: Long? = 1L
        val machinesChangedGens = CopyOnWriteArrayList<Long>()
        val wire = FakeWire()

        val coordinator = SpatialMachineManagementCoordinator(
            hubStorageLock = lock,
            state = state,
            defaultScope = scope,
            currentGenLocked = { gen },
            activeScopeLocked = { scope },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            liveConnectionStateLocked = { liveConnState },
            liveServerFeaturesLocked = { liveServerFeatures },
            liveSocketGenerationLocked = { liveSocketGen },
            currentMachinesRosterAuthoritySeqLocked = { rosterAuthoritySeq },
            advanceMachinesRosterAuthoritySeqLocked = { rosterAuthoritySeq += 1L },
            onReconcileMachinesLocked = { cur, nextMachines ->
                val byId = nextMachines.associateBy { it.id }
                cur.copy(
                    machines = nextMachines,
                    remoteScreenTargets = cur.remoteScreenTargets.mapNotNull { (id, target) ->
                        val row = byId[id] ?: return@mapNotNull null
                        id to target.copy(machineName = row.displayName)
                    }.toMap(),
                    activeRemoteScreenMachineId = cur.activeRemoteScreenMachineId?.takeIf { byId[it]?.online == true },
                )
            },
            onMachinesChanged = { g -> machinesChangedGens += g },
            ioDispatcher = ioDispatcher,
        ).apply {
            wireOverride = wire
        }

        init {
            val mode = initialState.workspaceMode as? WorkspaceMode.Live
            if (mode != null && mode.connectionState == ConnectionState.Online && liveSocketGen != null) {
                synchronized(lock) {
                    coordinator.onSocketReconnectedLocked(gen, null, liveSocketGen)
                    coordinator.markSocketReadyLocked(gen, null, liveSocketGen)
                    coordinator.onMachinesUpdatedLocked(gen, initialState.machines, sourceSocketGen = liveSocketGen)
                }
            }
        }

        fun applyAuthoritativeRosterLocked(
            machines: List<Machine>,
            sourceSocketGen: Long? = liveSocketGen,
        ) {
            synchronized(lock) {
                rosterAuthoritySeq += 1L
                val byId = machines.associateBy { it.id }
                state.value = state.value.copy(
                    machines = machines,
                    remoteScreenTargets = state.value.remoteScreenTargets.mapNotNull { (id, target) ->
                        val row = byId[id] ?: return@mapNotNull null
                        id to target.copy(machineName = row.displayName)
                    }.toMap(),
                    activeRemoteScreenMachineId = state.value.activeRemoteScreenMachineId?.takeIf { byId[it]?.online == true },
                )
                coordinator.onMachinesUpdatedLocked(gen, machines, sourceSocketGen = sourceSocketGen)
            }
        }
    }

    @Test
    fun modelHelpers_validateFeatureGatesRenameLimitsFormattingAndRedaction() {
        // Feature gates & revocation availability.
        assertTrue(SpatialMachineManagementModel.isManagementAvailable(WorkspaceMode.Demo))
        assertTrue(SpatialMachineManagementModel.isManagementAvailable(WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online)))
        assertFalse(SpatialMachineManagementModel.isManagementAvailable(WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Revoked)))
        assertFalse(SpatialMachineManagementModel.isManagementAvailable(WorkspaceMode.Unpaired))
        assertTrue(SpatialMachineManagementModel.canRename(isDemo = true, hubFeatures = emptySet()))
        assertTrue(SpatialMachineManagementModel.canRemove(isDemo = true, hubFeatures = emptySet()))
        assertFalse(SpatialMachineManagementModel.canRename(isDemo = false, hubFeatures = emptySet()))
        assertFalse(SpatialMachineManagementModel.canRemove(isDemo = false, hubFeatures = setOf("machine_rename")))
        assertTrue(SpatialMachineManagementModel.canRename(isDemo = false, hubFeatures = setOf("machine_rename")))
        assertTrue(SpatialMachineManagementModel.canRemove(isDemo = false, hubFeatures = setOf("machine_remove")))

        // Rename validation: empty resets to ID, single line (including Unicode line/paragraph separators), <= 40 code points.
        assertEquals(SpatialMachineRenameValidation.Valid(""), SpatialMachineManagementModel.validateRenameInput("   "))
        assertEquals(SpatialMachineRenameValidation.Valid("Studio Mac"), SpatialMachineManagementModel.validateRenameInput("  Studio Mac  "))
        assertEquals(SpatialMachineRenameValidation.Invalid, SpatialMachineManagementModel.validateRenameInput("Line1\nLine2"))
        assertEquals(SpatialMachineRenameValidation.Invalid, SpatialMachineManagementModel.validateRenameInput("Line1\rLine2"))
        assertEquals(SpatialMachineRenameValidation.Invalid, SpatialMachineManagementModel.validateRenameInput("Line1\u2028Line2"))
        assertEquals(SpatialMachineRenameValidation.Invalid, SpatialMachineManagementModel.validateRenameInput("Line1\u2029Line2"))
        assertEquals(SpatialMachineRenameValidation.Invalid, SpatialMachineManagementModel.validateRenameInput("Line1\u0085Line2"))
        assertEquals(SpatialMachineRenameValidation.Invalid, SpatialMachineManagementModel.validateRenameInput("Bad\u0007Bell"))
        val fortyEmoji = "\uD83D\uDE80".repeat(40)
        assertEquals(40, SpatialMachineManagementModel.codePointLength(fortyEmoji))
        assertEquals(SpatialMachineRenameValidation.Valid(fortyEmoji), SpatialMachineManagementModel.validateRenameInput(fortyEmoji))
        assertEquals(SpatialMachineRenameValidation.Invalid, SpatialMachineManagementModel.validateRenameInput(fortyEmoji + "x"))

        // LazyColumn key namespacing prevents collision even if a machine uses infrastructure IDs.
        assertNotEquals(
            SpatialMachineManagementModel.GATEWAY_QUOTAS_LIST_KEY,
            SpatialMachineManagementModel.MACHINES_EMPTY_LIST_KEY,
        )
        assertNotEquals(
            SpatialMachineManagementModel.GATEWAY_QUOTAS_LIST_KEY,
            SpatialMachineManagementModel.machineCardListKey("spacepro_gateway_quotas"),
        )
        assertNotEquals(
            SpatialMachineManagementModel.GATEWAY_QUOTAS_LIST_KEY,
            SpatialMachineManagementModel.machineCardListKey(SpatialMachineManagementModel.GATEWAY_QUOTAS_LIST_KEY),
        )
        assertNotEquals(
            SpatialMachineManagementModel.MACHINES_EMPTY_LIST_KEY,
            SpatialMachineManagementModel.machineCardListKey(SpatialMachineManagementModel.MACHINES_EMPTY_LIST_KEY),
        )

        // Deploy capability & phases.
        assertTrue(SpatialMachineManagementModel.canTriggerDeploy(testMachine("m1", canDeploy = true), localDeploying = false))
        assertFalse(SpatialMachineManagementModel.canTriggerDeploy(testMachine("m1", canDeploy = false), localDeploying = false))
        assertFalse(SpatialMachineManagementModel.canTriggerDeploy(testMachine("m1", deploying = true), localDeploying = false))
        assertFalse(SpatialMachineManagementModel.canTriggerDeploy(testMachine("m1"), localDeploying = true))
        assertEquals(SpatialDeployPhase.WaitingIdle, SpatialMachineManagementModel.deployPhaseOf("waiting_idle"))
        assertEquals(SpatialDeployPhase.Draining, SpatialMachineManagementModel.deployPhaseOf("draining"))
        assertEquals(SpatialDeployPhase.Transferring, SpatialMachineManagementModel.deployPhaseOf("TRANSFERRING"))
        assertEquals(SpatialDeployPhase.Restarting, SpatialMachineManagementModel.deployPhaseOf("restarting"))
        assertEquals(SpatialDeployPhase.Confirming, SpatialMachineManagementModel.deployPhaseOf("confirming"))
        assertEquals(SpatialDeployPhase.Unknown, SpatialMachineManagementModel.deployPhaseOf("other"))

        // Launcher health categorization (including SpacePro canonical working/failing vocabulary) & sources.
        assertEquals(SpatialLauncherHealthCategory.Ok, SpatialMachineManagementModel.launcherHealthCategory(LauncherHealth(state = "ok")))
        assertEquals(SpatialLauncherHealthCategory.Ok, SpatialMachineManagementModel.launcherHealthCategory(LauncherHealth(state = "working")))
        assertEquals(SpatialLauncherHealthCategory.Warning, SpatialMachineManagementModel.launcherHealthCategory(LauncherHealth(state = "degraded")))
        assertEquals(SpatialLauncherHealthCategory.Error, SpatialMachineManagementModel.launcherHealthCategory(LauncherHealth(state = "blocked")))
        assertEquals(SpatialLauncherHealthCategory.Error, SpatialMachineManagementModel.launcherHealthCategory(LauncherHealth(state = "failing")))
        assertEquals(SpatialLauncherHealthCategory.Unknown, SpatialMachineManagementModel.launcherHealthCategory(null))
        assertEquals(SpatialLauncherSourceKind.Managed, SpatialMachineManagementModel.launcherSourceKind("managed"))
        assertEquals(SpatialLauncherSourceKind.Path, SpatialMachineManagementModel.launcherSourceKind("path"))
        assertEquals(SpatialLauncherSourceKind.ShellProfile, SpatialMachineManagementModel.launcherSourceKind("zshrc"))
        assertEquals(SpatialLauncherSourceKind.Config, SpatialMachineManagementModel.launcherSourceKind("manual"))
        assertEquals(SpatialLauncherSourceKind.Other, SpatialMachineManagementModel.launcherSourceKind("custom-plugin"))
        assertNull(SpatialMachineManagementModel.launcherSourceKind("  "))

        // Quota ratio & localized requests suffix formatting.
        assertEquals(0.42f, SpatialMachineManagementModel.quotaRatio(QuotaWindow(usedRatio = 0.42))!!, 0.001f)
        assertEquals(0.5f, SpatialMachineManagementModel.quotaRatio(QuotaWindow(used = 50.0, limit = 100.0))!!, 0.001f)
        assertEquals(1.0f, SpatialMachineManagementModel.quotaRatio(QuotaWindow(used = 150.0, limit = 100.0))!!, 0.001f)
        assertNull(SpatialMachineManagementModel.quotaRatio(QuotaWindow(usedRatio = Double.NaN, used = Double.POSITIVE_INFINITY, limit = 0.0)))
        assertEquals("$12.50 / $100.00", SpatialMachineManagementModel.formatQuotaWindowAmount(QuotaWindow(used = 12.5, limit = 100.0, unit = "usd")))
        assertEquals("34% / 100%", SpatialMachineManagementModel.formatQuotaWindowAmount(QuotaWindow(used = 34.0, limit = 100.0, unit = "percent")))
        assertEquals("1.4M / 5.0M", SpatialMachineManagementModel.formatQuotaWindowAmount(QuotaWindow(used = 1_400_000.0, limit = 5_000_000.0, unit = "tokens")))
        assertEquals("64 / 200 次请求", SpatialMachineManagementModel.formatQuotaWindowAmount(QuotaWindow(used = 64.0, limit = 200.0, unit = "requests"), requestsSuffix = "次请求"))
        assertEquals("61%", SpatialMachineManagementModel.formatQuotaWindowAmount(QuotaWindow(usedRatio = 0.61)))

        // Error classification omits raw HubError enum-name defaults while preserving server messages.
        assertTrue(SpatialMachineManagementModel.isUnsupportedRoute(UnsupportedOperationException()))
        assertTrue(SpatialMachineManagementModel.isUnsupportedRoute(HubFailure(HubError.Server, status = 404)))
        assertTrue(SpatialMachineManagementModel.isUnsupportedRoute(HubFailure(HubError.Server, status = 501)))
        assertFalse(SpatialMachineManagementModel.isUnsupportedRoute(HubFailure(HubError.Server, status = 500)))
        val timeoutRes = SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Timeout))
        assertEquals(SpatialMachineErrorKind.Offline, timeoutRes.first)
        assertNull(timeoutRes.second)
        assertEquals(
            SpatialMachineErrorKind.InvalidName,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 400, code = "invalid_name")).first,
        )
        assertEquals(
            SpatialMachineErrorKind.Forbidden,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 403, code = "forbidden")).first,
        )
        assertEquals(
            SpatialMachineErrorKind.DefaultMachine,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 409, code = "default_machine")).first,
        )
        assertEquals(
            SpatialMachineErrorKind.LinkSwitchInProgress,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 409, code = "link_switch_in_progress")).first,
        )
        assertEquals(
            SpatialMachineErrorKind.Offline,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 503, code = "member_unreachable")).first,
        )
        assertEquals(
            SpatialMachineErrorKind.NotFound,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 404), treat404AsNotFound = true).first,
        )
        assertEquals(
            SpatialMachineErrorKind.Unsupported,
            SpatialMachineManagementModel.classifyFailure(HubFailure(HubError.Server, status = 404), treat404AsNotFound = false).first,
        )

        // Complete Authorization/Proxy-Authorization, multi-parameter schemes, structured JSON quoted secrets, cookies, URL credentials, and synthetic private host redaction.
        val syntheticPrivateHost = listOf("10", "0", "0", "1").joinToString(".")
        val leakedAuth = "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig"
        val redactedAuth = SpatialMachineManagementModel.redactErrorText(leakedAuth)!!
        assertFalse(redactedAuth.contains("eyJhbGciOiJIUzI1NiJ9"))
        assertFalse(redactedAuth.contains("payload.sig"))

        val leakedDigest = """Proxy-Authorization: Digest username="u", realm="corp}x", nonce="n123", response="deadbeef9999""""
        val redactedDigest = SpatialMachineManagementModel.redactErrorText(leakedDigest)!!
        assertFalse(redactedDigest.contains("n123"))
        assertFalse(redactedDigest.contains("deadbeef9999"))

        val leakedBasic = "Upstream failed: Basic dXNlcjpwYXNz trailing=secret99"
        val redactedBasic = SpatialMachineManagementModel.redactErrorText(leakedBasic)!!
        assertFalse(redactedBasic.contains("dXNlcjpwYXNz"))
        assertFalse(redactedBasic.contains("secret99"))

        val leakedEscapedJson = """{"raw":"{\"access_token\":\"esc secret 123\",\"ok\":true}"}"""
        val redactedEscapedJson = SpatialMachineManagementModel.redactErrorText(leakedEscapedJson)!!
        assertFalse(redactedEscapedJson.contains("esc secret 123"))

        val leakedArraySecret = """{"tokens": ["arr-secret-1", "arr-secret-2"], "next": "tail"}"""
        val redactedArraySecret = SpatialMachineManagementModel.redactErrorText(leakedArraySecret)!!
        assertFalse(redactedArraySecret.contains("arr-secret-1"))
        assertFalse(redactedArraySecret.contains("arr-secret-2"))

        val leakedSetCookie = "Set-Cookie: sid=setcookie123; Path=/; HttpOnly"
        val redactedSetCookie = SpatialMachineManagementModel.redactErrorText(leakedSetCookie)!!
        assertFalse(redactedSetCookie.contains("setcookie123"))

        val leakedGhPat = "Denied token github_pat_11ABCDEF1234567890_secret for repo"
        val redactedGhPat = SpatialMachineManagementModel.redactErrorText(leakedGhPat)!!
        assertFalse(redactedGhPat.contains("github_pat_11ABCDEF"))
        assertFalse(redactedGhPat.contains("secret"))

        // Unicode-escaped JSON keys, JSON-escaped URL slashes, truncated quotes, structured object secrets, and standalone auth schemes.
        val leakedUnicodeKey = """{"pass\u0077ord":["UNICODE_SENTINEL"]}"""
        val redactedUnicodeKey = SpatialMachineManagementModel.redactErrorText(leakedUnicodeKey)!!
        assertFalse(redactedUnicodeKey.contains("UNICODE_SENTINEL"))

        val leakedEscapedUrl = """{"url":"https:\/\/user:SLASH_SENTINEL@example.invalid"}"""
        val redactedEscapedUrl = SpatialMachineManagementModel.redactErrorText(leakedEscapedUrl)!!
        assertFalse(redactedEscapedUrl.contains("SLASH_SENTINEL"))

        val leakedTruncatedQuote = """{"password":"first TRUNC_SENTINEL"""
        val redactedTruncatedQuote = SpatialMachineManagementModel.redactErrorText(leakedTruncatedQuote)!!
        assertFalse(redactedTruncatedQuote.contains("TRUNC_SENTINEL"))

        val leakedObjectSecret = """{"secret":{"nested":"OBJ_SENTINEL"}}"""
        val redactedObjectSecret = SpatialMachineManagementModel.redactErrorText(leakedObjectSecret)!!
        assertFalse(redactedObjectSecret.contains("OBJ_SENTINEL"))

        val standaloneNegotiate = "Kerberos failed: Negotiate YII_NEGOTIATE_SENTINEL"
        assertFalse(SpatialMachineManagementModel.redactErrorText(standaloneNegotiate)!!.contains("YII_NEGOTIATE_SENTINEL"))

        val standaloneDigest = """Challenge rejected: Digest username="u", response="DIGEST_STANDALONE_SENTINEL""""
        assertFalse(SpatialMachineManagementModel.redactErrorText(standaloneDigest)!!.contains("DIGEST_STANDALONE_SENTINEL"))

        val standaloneAws4 = "Sig mismatch: AWS4-HMAC-SHA256 Credential=AKIA_STANDALONE/us-east-1, Signature=AWS4_SIG_SENTINEL"
        val redactedStandaloneAws4 = SpatialMachineManagementModel.redactErrorText(standaloneAws4)!!
        assertFalse(redactedStandaloneAws4.contains("AKIA_STANDALONE"))
        assertFalse(redactedStandaloneAws4.contains("AWS4_SIG_SENTINEL"))

        val leakedAws = "Authorization: AWS4-HMAC-SHA256 Credential=AKIA1234567890ABCDEF/us-east-1, Signature=feedface1234"
        val redactedAws = SpatialMachineManagementModel.redactErrorText(leakedAws)!!
        assertFalse(redactedAws.contains("AKIA1234567890ABCDEF"))
        assertFalse(redactedAws.contains("feedface1234"))

        val leakedJson = """Request denied: {"access_token": "tok with spaces 999", "client_secret": "s e c r e t"}"""
        val redactedJson = SpatialMachineManagementModel.redactErrorText(leakedJson)!!
        assertFalse(redactedJson.contains("tok with spaces 999"))
        assertFalse(redactedJson.contains("s e c r e t"))
        assertTrue(redactedJson.contains("Request denied"))

        // Round 5 counterexamples: embedded escaped quote, kv scheme payload, literal U+2028, standalone Bearer, escaped single-quote key.
        val leakedEscapedInnerQuote = """{"password":"first\"REMAINDER"}"""
        val redactedEscapedInnerQuote = SpatialMachineManagementModel.redactErrorText(leakedEscapedInnerQuote)!!
        assertFalse(redactedEscapedInnerQuote.contains("first"))
        assertFalse(redactedEscapedInnerQuote.contains("REMAINDER"))

        val leakedKvScheme = "token=Bearer SCHEME_REMAINDER"
        val redactedKvScheme = SpatialMachineManagementModel.redactErrorText(leakedKvScheme)!!
        assertFalse(redactedKvScheme.contains("Bearer"))
        assertFalse(redactedKvScheme.contains("SCHEME_REMAINDER"))

        val leakedLiteralLineSep = "Cookie: sid=SEP_REMAINDER\u2028trailing-after-sep"
        val redactedLiteralLineSep = SpatialMachineManagementModel.redactErrorText(leakedLiteralLineSep)!!
        assertFalse(redactedLiteralLineSep.contains("SEP_REMAINDER"))
        assertFalse(redactedLiteralLineSep.contains("trailing-after-sep"))

        val standaloneBearer = "Auth failed: Bearer STANDALONE_BEARER_SENTINEL"
        assertFalse(SpatialMachineManagementModel.redactErrorText(standaloneBearer)!!.contains("STANDALONE_BEARER_SENTINEL"))

        val escapedSingleQuoteKey = """{\'token\': \'ESC_SINGLE_SENTINEL\'}"""
        assertFalse(SpatialMachineManagementModel.redactErrorText(escapedSingleQuoteKey)!!.contains("ESC_SINGLE_SENTINEL"))

        // Round 6 counterexamples: compound underscore/kebab/camel sensitive keys (quoted & unquoted) + benign error preservation.
        for (compoundLeak in listOf(
            """{"api_token":"COMPOUND_SENTINEL"}""",
            "oauth_token=COMPOUND_SENTINEL",
            """{"signing_secret":"COMPOUND_SENTINEL"}""",
            """{"db_password":"COMPOUND_SENTINEL"}""",
            "private_key=COMPOUND_SENTINEL",
            """{"master_key":"COMPOUND_SENTINEL"}""",
            """{"access_key_id":"COMPOUND_SENTINEL"}""",
            """{"session_cookie":"COMPOUND_SENTINEL"}""",
            """{"x_auth_header":"COMPOUND_SENTINEL"}""",
            """{"apiToken":"COMPOUND_SENTINEL"}""",
            """{"x_proxy_authorization":"COMPOUND_SENTINEL"}""",
            """{"raw":"{\"github_token\":\"COMPOUND_SENTINEL\"}"}""",
        )) {
            val redacted = SpatialMachineManagementModel.redactErrorText(compoundLeak)!!
            assertFalse("Expected $compoundLeak to redact sentinel, got: $redacted", redacted.contains("COMPOUND_SENTINEL"))
        }
        val benignDiagnostic = """{"error":"rate limit exceeded"}"""
        assertEquals(benignDiagnostic, SpatialMachineManagementModel.redactErrorText(benignDiagnostic))
        val benignTokenPhrase = "Token expired: please re-authenticate"
        assertEquals(benignTokenPhrase, SpatialMachineManagementModel.redactErrorText(benignTokenPhrase))

        // Round 7 P1-1: Persona Link & pairing URLs (including sig= signatures) plus bare sig/signature kv fields.
        for (linkLeak in listOf(
            "Deployment failed: persona://link?sig=SIGNATURE_SENTINEL",
            "Deployment failed: persona://link?host=box&%73ig=SIGNATURE_SENTINEL",
            "Pairing failed: persona://pair?token=PAIR_SENTINEL&host=hub.example.test",
            "Upstream error: https://hub.example.test/api/v1/machines?sig=SIGNATURE_SENTINEL",
            """{"sig":"SIGNATURE_SENTINEL"}""",
            "link_sig=SIGNATURE_SENTINEL",
            """{"x_signature":"SIGNATURE_SENTINEL"}""",
        )) {
            val redacted = SpatialMachineManagementModel.redactErrorText(linkLeak)!!
            assertFalse("Expected $linkLeak to redact secret, got: $redacted", redacted.contains("SIGNATURE_SENTINEL"))
            assertFalse("Expected $linkLeak to redact pair secret, got: $redacted", redacted.contains("PAIR_SENTINEL"))
        }
        val benignDesign = """{"design":"clean"}"""
        assertEquals(benignDesign, SpatialMachineManagementModel.redactErrorText(benignDesign))

        // Round 9 P2-6: Externally supplied quota metadata (gateway, keyName, machine, pool name, usage/window labels) are redacted.
        val hostileQuotaAnswer = LauncherQuotaAnswer(
            machine = "m1?sig=MACHINE_SIG_SENTINEL",
            quota = LauncherQuota(
                gateway = "gw",
                gatewayName = "Bearer GW_NAME_SENTINEL",
                keyName = "persona://link?sig=KEY_SIG_SENTINEL",
            ),
        )
        val redactedHeader = SpatialMachineManagementModel.formatQuotaHeader(hostileQuotaAnswer)!!
        assertFalse("keyName sig must be redacted: $redactedHeader", redactedHeader.contains("KEY_SIG_SENTINEL"))
        assertFalse("gatewayName bearer must be redacted: $redactedHeader", redactedHeader.contains("GW_NAME_SENTINEL"))
        assertFalse("machine sig must be redacted: $redactedHeader", redactedHeader.contains("MACHINE_SIG_SENTINEL"))
        assertFalse(
            SpatialMachineManagementModel.redactQuotaLabel("api_token=POOL_NAME_SENTINEL")!!.contains("POOL_NAME_SENTINEL"),
        )
        assertFalse(
            SpatialMachineManagementModel.redactQuotaLabel("persona://pair?token=USAGE_LABEL_SENTINEL")!!.contains("USAGE_LABEL_SENTINEL"),
        )
        assertFalse(
            SpatialMachineManagementModel.redactQuotaLabel("Cookie: sid=WINDOW_LABEL_SENTINEL")!!.contains("WINDOW_LABEL_SENTINEL"),
        )

        // Round 11 P2-6: Launcher display title & model strings are sanitized without mutating launcher.name.
        val hostileLauncher = AgentLauncher(
            name = "claude",
            displayName = "Bearer DISPLAY_SENTINEL",
            model = "api_token=MODEL_SENTINEL",
        )
        val sanitizedTitle = SpatialMachineManagementModel.formatLauncherTitle(hostileLauncher)
        val sanitizedModel = SpatialMachineManagementModel.formatLauncherModel(hostileLauncher)!!
        assertFalse("Launcher title must redact bearer token: $sanitizedTitle", sanitizedTitle.contains("DISPLAY_SENTINEL"))
        assertFalse("Launcher model must redact api_token: $sanitizedModel", sanitizedModel.contains("MODEL_SENTINEL"))
        assertEquals("claude", hostileLauncher.name)

        val leakedCookie = "Cookie: sid=alpha123; auth_token=beta456; csrf=gamma789"
        val redactedCookie = SpatialMachineManagementModel.redactErrorText(leakedCookie)!!
        assertFalse(redactedCookie.contains("alpha123"))
        assertFalse(redactedCookie.contains("beta456"))
        assertFalse(redactedCookie.contains("gamma789"))

        val leakedUrl = "Failed at https://alice:s3cr3t@$syntheticPrivateHost/api sk-secret12345678\nstack trace"
        val redactedUrl = SpatialMachineManagementModel.redactErrorText(leakedUrl)!!
        assertFalse(redactedUrl.contains("alice:s3cr3t"))
        assertFalse(redactedUrl.contains(syntheticPrivateHost))
        assertFalse(redactedUrl.contains("sk-secret12345678"))
        assertFalse(redactedUrl.contains("\n"))
        assertTrue(redactedUrl.contains("[private-host]"))
        assertTrue(redactedUrl.contains("[redacted]"))
    }

    @Test
    fun liveRuntime_herdrStartCommittedBeforeDelayedReadCannotBeOverwrittenAndLaunchersPruneOrphans() = runBlocking {
        val m1 = testMachine("m1", name = "Studio", online = true)
        val m2 = testMachine("m2", name = "Offline Box", online = false)
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1, m2),
                machineManagement = SpatialMachineManagementState(hubGeneration = 1L),
            ),
        )

        // Ensure slow GET /herdr has entered wire, then startHerdr runs & commits BEFORE slow GET returns!
        val getEntered = CompletableDeferred<Unit>()
        val allowGetFinish = CompletableDeferred<Unit>()
        val startReturned = CompletableDeferred<Unit>()
        h.wire.herdrHandler = {
            getEntered.complete(Unit)
            timed { allowGetFinish.await() }
            HerdrState(autostart = true, running = false, known = true)
        }
        h.wire.startHerdrHandler = {
            HerdrState(autostart = true, running = true, known = true).also {
                startReturned.complete(Unit)
            }
        }
        h.wire.launchersHandler = {
            listOf(
                AgentLauncher(name = "claude", displayName = "Claude", model = "claude-sonnet-4-6", baseUrl = "https://gw-a.example.test"),
                AgentLauncher(name = "codex", displayName = "Codex", model = "gpt-5.4"),
            )
        }
        h.wire.launcherQuotaHandler = { mid, name, _ ->
            LauncherQuotaAnswer(machine = mid, quota = LauncherQuota(gateway = "gw-$name"))
        }

        h.coordinator.loadMachineRuntime("m1", forceRefresh = true, expectedHubGen = 1L)
        timed { getEntered.await() }
        h.coordinator.startHerdr("m1", expectedHubGen = 1L)
        timed { startReturned.await() }
        // Deterministically wait on StateFlow until startHerdr commits running=true BEFORE releasing the lagging GET!
        timed { h.state.first { it.machineManagement.forMachine("m1").herdr?.running == true } }
        allowGetFinish.complete(Unit)
        timed { h.coordinator.awaitActiveJobsForTest() }

        // Lagging GET /herdr MUST NOT overwrite freshly started running=true state.
        val detailAfterStart = h.state.value.machineManagement.forMachine("m1")
        assertEquals(true, detailAfterStart.herdr?.running)
        assertEquals(SpatialMachineNoticeKind.HerdrStarted, detailAfterStart.feedback?.noticeKind)
        assertEquals(2, detailAfterStart.launchers.size)

        // Round 7 P2-4: Subsequent authoritative GET /herdr returning running=false MUST clear stale HerdrStarted notice!
        h.wire.herdrHandler = { HerdrState(autostart = true, running = false, known = true) }
        h.coordinator.loadHerdr("m1", forceRefresh = true, expectedHubGen = 1L)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertEquals(false, h.state.value.machineManagement.forMachine("m1").herdr?.running)
        assertNull(h.state.value.machineManagement.forMachine("m1").feedback)

        // Round 7 P2-4: startHerdr returning running=false MUST NOT publish HerdrStarted!
        h.wire.startHerdrHandler = { HerdrState(autostart = true, running = false, known = true) }
        h.coordinator.startHerdr("m1", expectedHubGen = 1L)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertEquals(false, h.state.value.machineManagement.forMachine("m1").herdr?.running)
        assertNull(h.state.value.machineManagement.forMachine("m1").feedback)

        // Inspect quota for both launchers, then refresh launchers where "codex" disappeared -> codex quota must prune!
        h.coordinator.loadLauncherQuota("m1", "claude", forceRefresh = false, expectedHubGen = 1L)
        h.coordinator.loadLauncherQuota("m1", "codex", forceRefresh = false, expectedHubGen = 1L)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertEquals(setOf("claude", "codex"), h.state.value.machineManagement.forMachine("m1").quotaByLauncher.keys)

        h.wire.launchersHandler = {
            listOf(AgentLauncher(name = "claude", displayName = "Claude", model = "claude-sonnet-4-6", baseUrl = "https://gw-a.example.test"))
        }
        h.coordinator.loadLaunchers("m1", forceRefresh = true, expectedHubGen = 1L)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertEquals(setOf("claude"), h.state.value.machineManagement.forMachine("m1").quotaByLauncher.keys)

        // Round 7 P2-2: Same-name launcher reconfiguration invalidates BOTH cached quota AND in-flight quota (even if non-cancellable)!
        val quotaEntered = CompletableDeferred<Unit>()
        val releaseStaleQuota = CompletableDeferred<Unit>()
        h.wire.launcherQuotaHandler = { mid, _, _ ->
            quotaEntered.complete(Unit)
            withContext(NonCancellable) { timed { releaseStaleQuota.await() } }
            LauncherQuotaAnswer(machine = mid, quota = LauncherQuota(gateway = "gw-old-a"))
        }
        h.coordinator.loadLauncherQuota("m1", "claude", forceRefresh = true, expectedHubGen = 1L)
        timed { quotaEntered.await() }
        val staleQuotaJob = h.coordinator.activeTrackedJobsSnapshotForTest().single()
        h.wire.launchersHandler = {
            listOf(AgentLauncher(name = "claude", displayName = "Claude", model = "claude-opus-4-6", baseUrl = "https://gw-b.example.test"))
        }
        h.coordinator.loadLaunchers("m1", forceRefresh = true, expectedHubGen = 1L)
        timed {
            h.state.first {
                it.machineManagement.forMachine("m1").launchers.firstOrNull { l -> l.name == "claude" }?.baseUrl == "https://gw-b.example.test"
            }
        }
        assertTrue(h.state.value.machineManagement.forMachine("m1").quotaByLauncher.isEmpty())
        releaseStaleQuota.complete(Unit)
        timed { staleQuotaJob.join() }
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertTrue(
            "Late quota from previous launcher configuration must never attach to reconfigured same-name launcher",
            h.state.value.machineManagement.forMachine("m1").quotaByLauncher.isEmpty(),
        )

        // Starting herdr on an offline computer fails fast locally without hitting wire.
        val startCallsBefore = h.wire.startHerdrCalls.size
        h.coordinator.startHerdr("m2", expectedHubGen = 1L)
        assertEquals(startCallsBefore, h.wire.startHerdrCalls.size)
        assertEquals(SpatialMachineErrorKind.Offline, h.state.value.machineManagement.forMachine("m2").feedback?.errorKind)
    }

    @Test
    fun failedExplicitRefresh_preservesCachedRuntimeAndQuotaWhileSettingFailedFlagWithoutEnglishLiteral() = runBlocking {
        val m1 = testMachine("m1", name = "Studio", online = true)
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1),
                machineManagement = SpatialMachineManagementState(hubGeneration = 4L),
            ),
        )
        h.wire.herdrHandler = { HerdrState(autostart = true, running = true, known = true) }
        h.wire.launchersHandler = { listOf(AgentLauncher(name = "claude", displayName = "Claude")) }
        h.wire.launcherQuotaHandler = { mid, _, _ ->
            LauncherQuotaAnswer(machine = mid, quota = LauncherQuota(gateway = "anthropic"))
        }

        h.coordinator.loadMachineRuntime("m1", forceRefresh = true, expectedHubGen = 4L)
        h.coordinator.awaitActiveJobsForTest()
        h.coordinator.loadLauncherQuota("m1", "claude", forceRefresh = false, expectedHubGen = 4L)
        h.coordinator.awaitActiveJobsForTest()

        // Now fail explicit refreshes with bare exceptions (no detail string) -> cached data remains + failed=true, error=null (no "failed" English literal!).
        h.wire.herdrHandler = { throw RuntimeException() }
        h.wire.launchersHandler = { throw RuntimeException() }
        h.wire.launcherQuotaHandler = { _, _, _ -> throw RuntimeException() }

        h.coordinator.loadMachineRuntime("m1", forceRefresh = true, expectedHubGen = 4L)
        h.coordinator.loadLauncherQuota("m1", "claude", forceRefresh = true, expectedHubGen = 4L)
        h.coordinator.awaitActiveJobsForTest()

        val detail = h.state.value.machineManagement.forMachine("m1")
        assertNotNull(detail.herdr)
        assertTrue(detail.herdrFailed)
        assertNull(detail.herdrError)
        assertEquals(1, detail.launchers.size)
        assertTrue(detail.launchersFailed)
        assertNull(detail.launchersError)
        val qState = detail.quotaByLauncher["claude"]!!
        assertNotNull(qState.answer?.quota)
        assertTrue(qState.failed)
        assertNull(qState.error)

        // HTTP 200 error-only LauncherQuotaAnswer (quota=null, unsupported=false, error=...) MUST also preserve cached quota!
        h.wire.launcherQuotaHandler = { mid, _, _ ->
            LauncherQuotaAnswer(
                machine = mid,
                quota = null,
                unsupported = false,
                error = "upstream rate limit (Authorization: Bearer leak999)",
            )
        }
        h.coordinator.loadLauncherQuota("m1", "claude", forceRefresh = true, expectedHubGen = 4L)
        h.coordinator.awaitActiveJobsForTest()
        val qAfterHttp200Err = h.state.value.machineManagement.forMachine("m1").quotaByLauncher["claude"]!!
        assertEquals("anthropic", qAfterHttp200Err.answer?.quota?.gateway)
        assertTrue(qAfterHttp200Err.failed)
        assertTrue(qAfterHttp200Err.error?.contains("upstream rate limit") == true)
        assertFalse(qAfterHttp200Err.error?.contains("leak999") == true)

        // Uncached HTTP 200 error-only response with blank error MUST record failed=true with null error (rendered with localized fallback, never blank!).
        h.wire.launchersHandler = { listOf(AgentLauncher(name = "claude"), AgentLauncher(name = "codex")) }
        h.coordinator.loadLaunchers("m1", forceRefresh = true, expectedHubGen = 4L)
        h.coordinator.awaitActiveJobsForTest()
        h.wire.launcherQuotaHandler = { mid, _, _ ->
            LauncherQuotaAnswer(machine = mid, quota = null, unsupported = false, error = "   ")
        }
        h.coordinator.loadLauncherQuota("m1", "codex", forceRefresh = false, expectedHubGen = 4L)
        h.coordinator.awaitActiveJobsForTest()
        val uncachedBlankErr = h.state.value.machineManagement.forMachine("m1").quotaByLauncher["codex"]!!
        assertTrue(uncachedBlankErr.failed)
        assertNull(uncachedBlankErr.error)
        assertNotNull(uncachedBlankErr.answer)
        assertNull(uncachedBlankErr.answer?.quota)
        assertFalse(uncachedBlankErr.answer!!.unsupported)

        // Two-request sequence (P2-2): uncached HTTP 200 error-only answer followed by transport failure MUST drop obsolete answer so latest error wins!
        h.wire.launcherQuotaHandler = { mid, _, _ ->
            LauncherQuotaAnswer(machine = mid, quota = null, unsupported = false, error = "old upstream error")
        }
        h.coordinator.loadLauncherQuota("m1", "codex", forceRefresh = true, expectedHubGen = 4L)
        h.coordinator.awaitActiveJobsForTest()
        assertEquals("old upstream error", h.state.value.machineManagement.forMachine("m1").quotaByLauncher["codex"]?.error)

        h.wire.launcherQuotaHandler = { _, _, _ -> throw IllegalStateException("new transport error") }
        h.coordinator.loadLauncherQuota("m1", "codex", forceRefresh = true, expectedHubGen = 4L)
        h.coordinator.awaitActiveJobsForTest()
        val afterRetryFailure = h.state.value.machineManagement.forMachine("m1").quotaByLauncher["codex"]!!
        assertNull("Earlier error-only answer must not survive subsequent transport failure", afterRetryFailure.answer)
        assertTrue(afterRetryFailure.failed)
        assertEquals("new transport error", afterRetryFailure.error)
    }

    @Test
    fun preDispatchInvalidation_preventsDeleteAndQuotaFromHittingWireOrResurrectingOrphanedState() = runBlocking {
        // Use a paused StandardTestDispatcher so we can deterministically invalidate BETWEEN scheduling and dispatch!
        val paused = StandardTestDispatcher()
        val m1 = testMachine("m1", name = "Target Box")
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1),
                hubFeatures = setOf("machine_remove", "machine_rename"),
                machineManagement = SpatialMachineManagementState(hubGeneration = 6L),
            ),
            ioDispatcher = paused,
        )

        // 1) Confirm remove -> authoritative roster removes m1 BEFORE coroutine dispatches -> ZERO DELETE hits wire!
        h.coordinator.openRemoveConfirm("m1", expectedHubGen = 6L)
        val token = h.state.value.machineManagement.removePrompt!!.confirmToken
        h.coordinator.confirmRemove("m1", expectedConfirmToken = token, expectedHubGen = 6L)
        h.applyAuthoritativeRosterLocked(emptyList())
        paused.scheduler.advanceUntilIdle()
        h.coordinator.awaitActiveJobsForTest()
        assertTrue("Invalidated DELETE must never reach the wire", h.wire.removeCalls.isEmpty())
        assertTrue(h.state.value.machineManagement.byMachine.isEmpty())

        // 2) Quota before launchersLoaded is rejected (positive launcher membership required!).
        h.applyAuthoritativeRosterLocked(listOf(m1))
        h.coordinator.loadLauncherQuota("m1", "claude", forceRefresh = false, expectedHubGen = 6L)
        paused.scheduler.advanceUntilIdle()
        h.coordinator.awaitActiveJobsForTest()
        assertTrue("Quota before launchersLoaded must not hit wire", h.wire.launcherQuotaCalls.isEmpty())
        assertTrue(h.state.value.machineManagement.byMachine.isEmpty())

        // 3) Load launchers, schedule quota -> remove m1 BEFORE dispatch -> zero wire call, zero resurrected state!
        h.wire.launchersHandler = { listOf(AgentLauncher(name = "claude")) }
        h.coordinator.loadLaunchers("m1", forceRefresh = true, expectedHubGen = 6L)
        paused.scheduler.advanceUntilIdle()
        h.coordinator.loadLauncherQuota("m1", "claude", forceRefresh = false, expectedHubGen = 6L)
        h.applyAuthoritativeRosterLocked(emptyList())
        paused.scheduler.advanceUntilIdle()
        h.coordinator.awaitActiveJobsForTest()
        assertTrue("Orphaned quota must not hit wire", h.wire.launcherQuotaCalls.isEmpty())
        assertTrue("Orphaned machine row must not be resurrected", h.state.value.machineManagement.byMachine.isEmpty())

        // 4) Re-add m1 with two launchers, schedule quota for "codex", then refresh launchers dropping "codex" -> stays absent!
        h.applyAuthoritativeRosterLocked(listOf(m1))
        h.wire.launchersHandler = {
            listOf(AgentLauncher(name = "claude"), AgentLauncher(name = "codex"))
        }
        h.coordinator.loadLaunchers("m1", forceRefresh = true, expectedHubGen = 6L)
        paused.scheduler.advanceUntilIdle()
        h.coordinator.loadLauncherQuota("m1", "codex", forceRefresh = false, expectedHubGen = 6L)
        h.wire.launchersHandler = { listOf(AgentLauncher(name = "claude")) }
        h.coordinator.loadLaunchers("m1", forceRefresh = true, expectedHubGen = 6L)
        paused.scheduler.advanceUntilIdle()
        h.coordinator.awaitActiveJobsForTest()
        assertFalse("codex" in h.state.value.machineManagement.forMachine("m1").quotaByLauncher)

        // 5) Capability withdrawal before dispatch prevents BOTH rename AND DELETE from reaching the wire!
        h.coordinator.openRename("m1", expectedHubGen = 6L)
        h.coordinator.submitRename("m1", overrideName = "Should Not Dispatch", expectedHubGen = 6L)
        // Withdraw machine_rename capability directly (without even calling onHubFeaturesUpdatedLocked) -> pre-dispatch check blocks wire!
        synchronized(h.lock) {
            h.state.value = h.state.value.copy(hubFeatures = setOf("machine_remove"))
        }
        paused.scheduler.advanceUntilIdle()
        h.coordinator.awaitActiveJobsForTest()
        assertTrue("Withdrawn machine_rename must not dispatch PUT /name", h.wire.renameCalls.isEmpty())

        h.coordinator.openRemoveConfirm("m1", expectedHubGen = 6L)
        val rmTok = h.state.value.machineManagement.removePrompt!!.confirmToken
        h.coordinator.confirmRemove("m1", expectedConfirmToken = rmTok, expectedHubGen = 6L)
        // Withdraw machine_remove capability directly -> pre-dispatch check blocks DELETE!
        synchronized(h.lock) {
            h.state.value = h.state.value.copy(hubFeatures = emptySet())
        }
        paused.scheduler.advanceUntilIdle()
        h.coordinator.awaitActiveJobsForTest()
        assertTrue("Withdrawn machine_remove must not dispatch DELETE", h.wire.removeCalls.isEmpty())

        // Also verify eager onHubFeaturesUpdatedLocked clears open prompt/draft immediately.
        synchronized(h.lock) {
            h.state.value = h.state.value.copy(hubFeatures = setOf("machine_remove"))
        }
        h.coordinator.openRemoveConfirm("m1", expectedHubGen = 6L)
        assertNotNull(h.state.value.machineManagement.removePrompt)
        synchronized(h.lock) {
            h.state.value = h.state.value.copy(hubFeatures = emptySet())
            h.coordinator.onHubFeaturesUpdatedLocked(6L, emptySet())
        }
        // 6) Live connection authority changes BEFORE async UI collectors copy into state.value (P1-2):
        //    state.value.hubFeatures STILL contains machine_rename & machine_remove and workspaceMode is STILL Online,
        //    but liveServerFeatures / liveConnState on the connection already withdrew capability / revoked!
        synchronized(h.lock) {
            h.state.value = h.state.value.copy(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                hubFeatures = setOf("machine_rename", "machine_remove"),
            )
            h.liveConnState = ConnectionState.Online
            h.liveServerFeatures = setOf("machine_rename", "machine_remove")
        }
        h.coordinator.openRename("m1", expectedHubGen = 6L)
        h.coordinator.submitRename("m1", overrideName = "Live Conn Feature Withdrawn", expectedHubGen = 6L)
        synchronized(h.lock) {
            // Live connection drops machine_rename BEFORE UI collector updates state.value.hubFeatures!
            h.liveServerFeatures = setOf("machine_remove")
        }
        paused.scheduler.advanceUntilIdle()
        h.coordinator.awaitActiveJobsForTest()
        assertTrue("Stale UI hubFeatures must not bypass live connection feature withdrawal", h.wire.renameCalls.isEmpty())

        h.coordinator.openRemoveConfirm("m1", expectedHubGen = 6L)
        val liveTok = h.state.value.machineManagement.removePrompt!!.confirmToken
        h.coordinator.confirmRemove("m1", expectedConfirmToken = liveTok, expectedHubGen = 6L)
        synchronized(h.lock) {
            // Live connection transitions to Revoked BEFORE UI collector updates state.value.workspaceMode!
            h.liveConnState = ConnectionState.Revoked
        }
        paused.scheduler.advanceUntilIdle()
        h.coordinator.awaitActiveJobsForTest()
        assertTrue("Stale UI Online mode must not bypass live connection Revoked state", h.wire.removeCalls.isEmpty())

        // 7) Live capability withdrawal at completion (while HTTP rename/remove is suspended on wire, with stale UI hubFeatures)
        //    must discard both completion results without applying roster mutations or calling onMachinesChanged!
        val h2 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1),
                hubFeatures = setOf("machine_rename", "machine_remove"),
                machineManagement = SpatialMachineManagementState(hubGeneration = 10L),
            ),
        )
        h2.liveConnState = ConnectionState.Online
        h2.liveServerFeatures = setOf("machine_rename", "machine_remove")
        val renameEntered = CompletableDeferred<Unit>()
        val allowRenameFinish = CompletableDeferred<Unit>()
        h2.wire.renameHandler = { _, name ->
            renameEntered.complete(Unit)
            timed { allowRenameFinish.await() }
            name
        }
        h2.coordinator.openRename("m1", expectedHubGen = 10L)
        h2.coordinator.submitRename("m1", overrideName = "Should Not Commit", expectedHubGen = 10L)
        timed { renameEntered.await() }
        synchronized(h2.lock) {
            // Withdraw machine_rename on live connection while state.value.hubFeatures STILL contains it!
            h2.liveServerFeatures = setOf("machine_remove")
        }
        allowRenameFinish.complete(Unit)
        timed { h2.coordinator.awaitActiveJobsForTest() }
        assertEquals("Target Box", h2.state.value.machines.first().name)
        assertNull(h2.state.value.machineManagement.renameDraft)
        assertTrue(h2.machinesChangedGens.isEmpty())

        val removeEntered = CompletableDeferred<Unit>()
        val allowRemoveFinish = CompletableDeferred<Unit>()
        h2.wire.removeHandler = {
            removeEntered.complete(Unit)
            timed { allowRemoveFinish.await() }
            MachineRemoveResult(restartRequired = false)
        }
        h2.coordinator.openRemoveConfirm("m1", expectedHubGen = 10L)
        val suspendRmTok = h2.state.value.machineManagement.removePrompt!!.confirmToken
        h2.coordinator.confirmRemove("m1", expectedConfirmToken = suspendRmTok, expectedHubGen = 10L)
        timed { removeEntered.await() }
        synchronized(h2.lock) {
            // Withdraw machine_remove on live connection while state.value.hubFeatures STILL contains it!
            h2.liveServerFeatures = emptySet()
        }
        allowRemoveFinish.complete(Unit)
        timed { h2.coordinator.awaitActiveJobsForTest() }
        assertEquals(1, h2.state.value.machines.size)
        assertNull(h2.state.value.machineManagement.removePrompt)
        assertFalse(h2.state.value.machineManagement.forMachine("m1").removing)
        assertTrue(h2.machinesChangedGens.isEmpty())
    }

    @Test
    fun revocation_clearsCachedManagementStateCancelsJobsAndBlocksSubsequentRequests() = runBlocking {
        val m1 = testMachine("m1", name = "Studio")
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1),
                hubFeatures = setOf("machine_rename", "machine_remove"),
                machineManagement = SpatialMachineManagementState(hubGeneration = 9L),
            ),
        )
        val entered = CompletableDeferred<Unit>()
        val inFlightGate = CompletableDeferred<Unit>()
        h.wire.gatewayQuotasHandler = {
            entered.complete(Unit)
            withContext(NonCancellable) { timed { inFlightGate.await() } }
            listOf(LauncherQuotaAnswer(machine = "m1", quota = LauncherQuota(gateway = "gw")))
        }

        h.coordinator.toggleGatewayQuotas(expectedHubGen = 9L)
        timed { entered.await() }
        val revokedJob = h.coordinator.activeTrackedJobsSnapshotForTest().single()
        assertTrue(h.state.value.machineManagement.gatewayQuotas.loading)

        // Simulate ConnectionState.Revoked transition while wire call is actively in flight.
        synchronized(h.lock) {
            h.coordinator.clearLocked()
            h.state.value = h.state.value.copy(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Revoked),
                machineManagement = SpatialMachineManagementState(hubGeneration = 9L),
            )
        }
        inFlightGate.complete(Unit)
        timed { revokedJob.join() }
        timed { h.coordinator.awaitActiveJobsForTest() }

        // Non-cancellable late completion MUST NOT restore cleared data, and new requests while revoked MUST be rejected!
        assertFalse(h.state.value.machineManagement.gatewayQuotas.loaded)
        assertFalse(h.state.value.machineManagement.gatewayQuotas.loading)
        assertTrue(h.state.value.machineManagement.gatewayQuotas.gateways.isEmpty())
        assertEquals(0, h.coordinator.trackedBookkeepingSizeForTest())
        val callsBefore = h.wire.herdrCalls.size + h.wire.reconnectCalls.size
        h.coordinator.loadMachineRuntime("m1", forceRefresh = true, expectedHubGen = 9L)
        h.coordinator.reconnectMachine("m1", expectedHubGen = 9L)
        h.coordinator.openRename("m1", expectedHubGen = 9L)
        h.coordinator.openRemoveConfirm("m1", expectedHubGen = 9L)
        h.coordinator.toggleGatewayQuotas(expectedHubGen = 9L)
        h.coordinator.awaitActiveJobsForTest()
        assertEquals(callsBefore, h.wire.herdrCalls.size + h.wire.reconnectCalls.size)
        assertNull(h.state.value.machineManagement.renameDraft)
        assertNull(h.state.value.machineManagement.removePrompt)
        assertFalse(h.state.value.machineManagement.gatewayQuotas.expanded)
    }

    @Test
    fun authoritativeRosterEventFirstRemoval_clearsSelectedMachineFilterEvenWithoutManagementRow() {
        val m1 = testMachine("m1", name = "Studio")
        val m2 = testMachine("m2", name = "Worker")
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1, m2),
                selectedMachineFilterId = "m2",
                activeRemoteScreenMachineId = "m2",
                remoteScreenTargets = mapOf(
                    "m2" to RemoteScreenTarget(machineId = "m2", machineName = "Worker", os = null),
                ),
                machineManagement = SpatialMachineManagementState(hubGeneration = 2L),
            ),
        )
        assertTrue(h.state.value.machineManagement.byMachine.isEmpty())
        h.applyAuthoritativeRosterLocked(listOf(m1))
        assertNull(h.state.value.selectedMachineFilterId)
        assertNull(h.state.value.activeRemoteScreenMachineId)
        assertFalse("m2" in h.state.value.remoteScreenTargets)
    }

    @Test
    fun controllerIntegration_authoritativeHttpSnapshotAndWsEventsBidirectionallyFenceMutations() = runBlocking {
        val controller = SpatialAppController()
        val m1 = testMachine("m1", name = "Initial Name")
        val m2 = testMachine("m2", name = "Second Box")
        val wire = FakeWire()
        controller.machineManagementWireOverrideForTest = wire
        controller.mutateStateForTest {
            it.copy(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1, m2),
                selectedMachineFilterId = "m2",
                hubFeatures = setOf("machine_rename", "machine_remove"),
            )
        }
        val hubGen = controller.state.value.machineManagement.hubGeneration

        // 1) Pre-mutation HTTP snapshot captured before a local rename MUST NOT overwrite the committed local rename!
        val preMutationRosterSeq = controller.currentMachinesRosterAuthoritySeqForTest()
        wire.renameHandler = { _, name -> name }
        controller.openRenameMachine("m1", expectedHubGen = hubGen)
        controller.submitRenameMachine("m1", overrideName = "Fresh Local Name", expectedHubGen = hubGen)
        controller.awaitMachineManagementJobsForTest()
        assertEquals("Fresh Local Name", controller.state.value.machines.first { it.id == "m1" }.name)
        controller.reconcileLiveSnapshotForTest(
            machines = listOf(m1.copy(name = "Stale Pre-Mutation Snapshot"), m2),
            startRosterAuthoritySeq = preMutationRosterSeq,
        )
        assertEquals("Fresh Local Name", controller.state.value.machines.first { it.id == "m1" }.name)

        // 2) Authoritative HTTP snapshot arriving while PUT /name is in flight fences optimistic rename overwrite!
        val renameGate = CompletableDeferred<Unit>()
        wire.renameHandler = { _, name ->
            timed { renameGate.await() }
            name
        }
        controller.openRenameMachine("m1", expectedHubGen = hubGen)
        controller.submitRenameMachine("m1", overrideName = "Local Stale Name", expectedHubGen = hubGen)
        controller.reconcileLiveSnapshotForTest(machines = listOf(m1.copy(name = "Snapshot Authoritative Name"), m2))
        renameGate.complete(Unit)
        controller.awaitMachineManagementJobsForTest()
        assertEquals("Snapshot Authoritative Name", controller.state.value.machines.first { it.id == "m1" }.name)

        // 3) Live MachinesEvent removing selected m2 clears selectedMachineFilterId + prompt cleanly!
        val mgmtCoord = controller.machineManagementCoordinatorForTest()
        mgmtCoord.liveSocketGenerationOverrideForTest = { 1L }
        synchronized(controller.runtimeForTest().hubStorageLock) {
            mgmtCoord.onSocketReconnectedLocked(hubGen, null, 1L)
            mgmtCoord.markSocketReadyLocked(hubGen, null, 1L)
        }
        controller.reconcileLiveSnapshotForTest(
            machines = listOf(m1.copy(name = "Snapshot Authoritative Name"), m2),
            sourceSocketGen = 1L,
        )
        controller.openRemoveMachineConfirm("m2", expectedHubGen = hubGen)
        assertNotNull(controller.state.value.machineManagement.removePrompt)
        controller.applyServerEventForTest(MachinesEvent(listOf(m1.copy(name = "Snapshot Authoritative Name"))))
        assertNull(controller.state.value.selectedMachineFilterId)
        assertNull(controller.state.value.machineManagement.removePrompt)
        mgmtCoord.liveSocketGenerationOverrideForTest = null

        // 4) Post-mutation / pre-refresh revocation fence: if ConnectionState.Revoked arrives before snapshot refresh, ZERO refresh triggers!
        val refreshCount = AtomicInteger(0)
        controller.snapshotRefreshOverrideForTest = { _, _ -> refreshCount.incrementAndGet() }
        controller.mutateStateForTest {
            it.copy(workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Revoked))
        }
        wire.reconnectHandler = {}
        controller.reconnectMachine("m1", expectedHubGen = hubGen)
        controller.awaitMachineManagementJobsForTest()
        assertEquals(0, refreshCount.get())

        // Simulate revocation racing inside wire.rename right before returning (post-success / pre-refresh window).
        controller.mutateStateForTest {
            it.copy(workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online))
        }
        wire.renameHandler = { _, name ->
            controller.mutateStateForTest {
                it.copy(workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Revoked))
            }
            name
        }
        controller.openRenameMachine("m1", expectedHubGen = hubGen)
        controller.submitRenameMachine("m1", overrideName = "Revoked Race", expectedHubGen = hubGen)
        controller.awaitMachineManagementJobsForTest()
        assertEquals(0, refreshCount.get())

        // Direct requestLiveSnapshotRefresh while Revoked must refuse to schedule/dispatch any snapshot fetch!
        val snapshotOverrideCalls = AtomicInteger(0)
        var callbackResult: Boolean? = null
        controller.connectionCoordinatorForTest().liveSnapshotRefreshOverrideForTest = {
            snapshotOverrideCalls.incrementAndGet()
            true
        }
        controller.connectionCoordinatorForTest().requestLiveSnapshotRefresh(expectedHubGen = hubGen) { ok ->
            callbackResult = ok
        }
        assertEquals(0, snapshotOverrideCalls.get())
        assertEquals(false, callbackResult)

        // Completed-fetch / pending-commit revocation window: revocation advances snapshotSeq and blocks late reconciliation!
        controller.mutateStateForTest {
            it.copy(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1.copy(name = "Pre-Revoke Name")),
            )
        }
        val preRevokeSnapshotSeq = controller.connectionCoordinatorForTest().currentSnapshotSeqForTest()
        // Simulate revocation firing AFTER fetch completed and BEFORE commit lock is acquired.
        synchronized(controller.runtimeForTest().hubStorageLock) {
            controller.connectionCoordinatorForTest().invalidateOnLiveRevocationLocked()
        }
        val postRevokeSnapshotSeq = controller.connectionCoordinatorForTest().currentSnapshotSeqForTest()
        assertTrue("Revocation must advance snapshotSeq", postRevokeSnapshotSeq > preRevokeSnapshotSeq)
        val rejectedResult = synchronized(controller.runtimeForTest().hubStorageLock) {
            controller.connectionCoordinatorForTest().reconcileLiveSnapshotLocked(
                machines = listOf(m1.copy(name = "Stale Completed Fetch Name")),
                sessions = listOf(
                    persona.core.contracts.Session(machineId = "m1", sessionId = "s-revoked", title = "Should Not Apply"),
                ),
                interactions = null,
                mainAssistantId = null,
                expectedSnapshotSeq = preRevokeSnapshotSeq,
            )
        }
        assertFalse("Revoked/stale snapshot must explicitly report applied=false", rejectedResult.applied)
        assertEquals("Pre-Revoke Name", controller.state.value.machines.first { it.id == "m1" }.name)
        assertTrue("Rejected snapshot must not mutate sessions", controller.state.value.sessions.none { it.sessionId == "s-revoked" })

        // Queued MachinesEvent through the REAL production live-connection branch (P2-1):
        // 1) Revoked OkHttpHubConnection while UI workspaceMode is STILL Online -> REJECTED!
        // 2) Replaced OkHttpHubConnection -> REJECTED!
        // 3) Demo mode (null liveConnection, Demo workspaceMode) -> ACCEPTED!
        val liveConn1 = persona.core.hub.OkHttpHubConnection(
            config = persona.core.hub.HubConnectionConfig(
                hubId = "hub-1",
                fingerprint = null,
                token = "tok",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = persona.core.hub.HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        val liveConn2 = persona.core.hub.OkHttpHubConnection(
            config = persona.core.hub.HubConnectionConfig(
                hubId = "hub-1",
                fingerprint = null,
                token = "tok2",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = persona.core.hub.HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        try {
            controller.mutateStateForTest {
                it.copy(
                    workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                    machines = listOf(m1.copy(name = "Pre-Revoke Name"), m2),
                    selectedMachineFilterId = "m2",
                    remoteScreenTargets = mapOf("m2" to RemoteScreenTarget(machineId = "m2", machineName = "Second Box", os = null)),
                )
            }
            synchronized(controller.runtimeForTest().hubStorageLock) {
                controller.runtimeForTest().activeLiveConnection = liveConn1
            }
            controller.eventDispatcherForTest().liveConnectionStateOverrideForTest = { conn ->
                if (conn === liveConn1) ConnectionState.Revoked else ConnectionState.Online
            }
            val eventSeqBefore = controller.currentMachinesEventSeqForTest()
            val rosterSeqBefore = controller.currentMachinesRosterAuthoritySeqForTest()
            controller.applyServerEventForTest(
                event = MachinesEvent(listOf(m1.copy(name = "Post-Revoke Live Event"))),
                liveConnectionOverride = liveConn1,
            )
            assertEquals(eventSeqBefore, controller.currentMachinesEventSeqForTest())
            assertEquals(rosterSeqBefore, controller.currentMachinesRosterAuthoritySeqForTest())
            assertEquals(2, controller.state.value.machines.size)
            assertEquals("Pre-Revoke Name", controller.state.value.machines.first { it.id == "m1" }.name)
            assertEquals("m2", controller.state.value.selectedMachineFilterId)
            assertTrue("m2" in controller.state.value.remoteScreenTargets)

            // Replaced connection (activeLiveConnection = liveConn2, queued event carries liveConn1) -> REJECTED!
            controller.eventDispatcherForTest().liveConnectionStateOverrideForTest = { ConnectionState.Online }
            synchronized(controller.runtimeForTest().hubStorageLock) {
                controller.runtimeForTest().activeLiveConnection = liveConn2
            }
            controller.applyServerEventForTest(
                event = MachinesEvent(listOf(m1.copy(name = "Replaced Conn Event"))),
                liveConnectionOverride = liveConn1,
            )
            assertEquals(eventSeqBefore, controller.currentMachinesEventSeqForTest())
            assertEquals(rosterSeqBefore, controller.currentMachinesRosterAuthoritySeqForTest())
            assertEquals("Pre-Revoke Name", controller.state.value.machines.first { it.id == "m1" }.name)

            // Demo mode event -> ACCEPTED!
            synchronized(controller.runtimeForTest().hubStorageLock) {
                controller.runtimeForTest().activeLiveConnection = null
            }
            controller.eventDispatcherForTest().liveConnectionStateOverrideForTest = null
            controller.mutateStateForTest { it.copy(workspaceMode = WorkspaceMode.Demo) }
            controller.applyServerEventForTest(MachinesEvent(listOf(m1.copy(name = "Demo Updated"))))
            assertTrue(controller.currentMachinesEventSeqForTest() > eventSeqBefore)
            assertTrue(controller.currentMachinesRosterAuthoritySeqForTest() > rosterSeqBefore)
            assertEquals(listOf("m1"), controller.state.value.machines.map { it.id })
            assertEquals("Demo Updated", controller.state.value.machines.first().name)
            assertNull(controller.state.value.selectedMachineFilterId)
        } finally {
            controller.eventDispatcherForTest().liveConnectionStateOverrideForTest = null
            synchronized(controller.runtimeForTest().hubStorageLock) {
                controller.runtimeForTest().activeLiveConnection = null
            }
            liveConn1.close()
            liveConn2.close()
        }
    }

    @Test
    fun liveGatewayQuotas_autoLoadOnExpandAndHandleUnsupported404() = runBlocking {
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(testMachine("m1", name = "Studio")),
                machineManagement = SpatialMachineManagementState(hubGeneration = 3L),
            ),
        )
        h.wire.gatewayQuotasHandler = {
            listOf(LauncherQuotaAnswer(machine = "m1", quota = LauncherQuota(gateway = "anthropic")))
        }

        h.coordinator.toggleGatewayQuotas(expectedHubGen = 3L)
        h.coordinator.awaitActiveJobsForTest()
        assertTrue(h.state.value.machineManagement.gatewayQuotas.expanded)
        assertTrue(h.state.value.machineManagement.gatewayQuotas.loaded)
        assertEquals(1, h.state.value.machineManagement.gatewayQuotas.gateways.size)
        assertEquals(1, h.wire.gatewayQuotasCallCount.get())

        // Collapse & re-expand uses cache without firing an extra request.
        h.coordinator.toggleGatewayQuotas(expectedHubGen = 3L)
        h.coordinator.toggleGatewayQuotas(expectedHubGen = 3L)
        h.coordinator.awaitActiveJobsForTest()
        assertEquals(1, h.wire.gatewayQuotasCallCount.get())

        // Explicit refresh hits wire and classifies 404 as unsupported, clearing obsolete cached gateways/loaded flag!
        h.wire.gatewayQuotasHandler = { throw HubFailure(HubError.Server, status = 404) }
        h.coordinator.refreshGatewayQuotas(forceRefresh = true, expectedHubGen = 3L)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertTrue(h.state.value.machineManagement.gatewayQuotas.unsupported)
        assertFalse(h.state.value.machineManagement.gatewayQuotas.loaded)
        assertTrue(h.state.value.machineManagement.gatewayQuotas.gateways.isEmpty())
        assertNull(h.state.value.machineManagement.gatewayQuotas.error)
        assertFalse(h.state.value.machineManagement.gatewayQuotas.failed)

        // Round 7 P2-3: Explicit retry recovers cleanly once server support is restored!
        h.wire.gatewayQuotasHandler = {
            listOf(
                LauncherQuotaAnswer(machine = "m1", quota = LauncherQuota(gateway = "anthropic")),
                LauncherQuotaAnswer(machine = "m2", quota = LauncherQuota(gateway = "openai")),
                LauncherQuotaAnswer(machine = null, quota = LauncherQuota(gateway = "hub-shared")),
            )
        }
        h.applyAuthoritativeRosterLocked(listOf(testMachine("m1", name = "Studio"), testMachine("m2", name = "Worker")))
        h.coordinator.refreshGatewayQuotas(forceRefresh = true, expectedHubGen = 3L)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertFalse(h.state.value.machineManagement.gatewayQuotas.unsupported)
        assertTrue(h.state.value.machineManagement.gatewayQuotas.loaded)
        assertEquals(3, h.state.value.machineManagement.gatewayQuotas.gateways.size)

        // Round 8 P2-4: Authoritative roster removing m2 immediately prunes m2 from cached gatewayQuotas while
        // preserving genuinely hub-wide (machine=null) and surviving m1 entries, and invalidates loaded so
        // collapse+reopen triggers a fresh fetch; an in-flight gateway request from before removal is also rejected!
        val gwEntered = CompletableDeferred<Unit>()
        val releaseStaleGw = CompletableDeferred<Unit>()
        h.wire.gatewayQuotasHandler = {
            gwEntered.complete(Unit)
            withContext(NonCancellable) { timed { releaseStaleGw.await() } }
            listOf(
                LauncherQuotaAnswer(machine = "m2", quota = LauncherQuota(gateway = "stale-m2")),
                LauncherQuotaAnswer(machine = null, quota = LauncherQuota(gateway = "hub-shared")),
            )
        }
        h.coordinator.refreshGatewayQuotas(forceRefresh = true, expectedHubGen = 3L)
        timed { gwEntered.await() }
        val staleGwJob = h.coordinator.activeTrackedJobsSnapshotForTest().single()
        h.applyAuthoritativeRosterLocked(listOf(testMachine("m1", name = "Studio")))
        assertEquals(listOf("m1", null), h.state.value.machineManagement.gatewayQuotas.gateways.map { it.machine })
        assertFalse(h.state.value.machineManagement.gatewayQuotas.loaded)
        releaseStaleGw.complete(Unit)
        timed { staleGwJob.join() }
        assertEquals(listOf("m1", null), h.state.value.machineManagement.gatewayQuotas.gateways.map { it.machine })

        // Collapsing & reopening after removal fetches fresh gateway quotas!
        val callsBeforeReopen = h.wire.gatewayQuotasCallCount.get()
        h.wire.gatewayQuotasHandler = {
            listOf(LauncherQuotaAnswer(machine = null, quota = LauncherQuota(gateway = "hub-shared")))
        }
        h.coordinator.toggleGatewayQuotas(expectedHubGen = 3L) // collapse
        h.coordinator.toggleGatewayQuotas(expectedHubGen = 3L) // reopen
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertEquals(callsBeforeReopen + 1, h.wire.gatewayQuotasCallCount.get())
        assertEquals(listOf<String?>(null), h.state.value.machineManagement.gatewayQuotas.gateways.map { it.machine })
        assertEquals(0, h.coordinator.trackedBookkeepingSizeForTest())
    }

    @Test
    fun liveRenameAndRemove_enforceMonotonicConfirmTokenRestartRequiredAndFencing() = runBlocking {
        val m1 = testMachine("m1", name = "Hub Host")
        val m2 = testMachine("m2", name = "Worker Mac")
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1, m2),
                selectedMachineFilterId = "m2",
                activeRemoteScreenMachineId = "m2",
                remoteScreenTargets = mapOf(
                    "m1" to RemoteScreenTarget(machineId = "m1", machineName = "Hub Host", os = null),
                    "m2" to RemoteScreenTarget(machineId = "m2", machineName = "Worker Mac", os = null),
                ),
                hubFeatures = setOf("machine_remove", "machine_rename"),
                machineManagement = SpatialMachineManagementState(hubGeneration = 5L),
            ),
        )

        // Valid rename advances roster authority seq & updates remoteScreenTargets.
        val seqBeforeRename = h.rosterAuthoritySeq
        h.wire.renameHandler = { _, name -> name }
        h.coordinator.openRename("m1", expectedHubGen = 5L)
        h.coordinator.submitRename("m1", overrideName = "Hub Primary", expectedHubGen = 5L)
        h.coordinator.awaitActiveJobsForTest()
        assertEquals("Hub Primary", h.state.value.machines.first { it.id == "m1" }.name)
        assertEquals("Hub Primary", h.state.value.remoteScreenTargets["m1"]?.machineName)
        assertTrue(h.rosterAuthoritySeq > seqBeforeRename)

        // Open confirm, open rename, reopen confirm -> stale token MUST be rejected!
        h.coordinator.openRemoveConfirm("m1", expectedHubGen = 5L)
        val staleToken = h.state.value.machineManagement.removePrompt!!.confirmToken
        h.coordinator.openRename("m1", expectedHubGen = 5L)
        h.coordinator.openRemoveConfirm("m1", expectedHubGen = 5L)
        val freshToken = h.state.value.machineManagement.removePrompt!!.confirmToken
        assertTrue(freshToken > staleToken)
        h.coordinator.confirmRemove("m1", expectedConfirmToken = staleToken, expectedHubGen = 5L)
        assertTrue(h.wire.removeCalls.isEmpty())

        // Remove returning restartRequired=true retains machine + shows persistent restart banner.
        h.wire.removeHandler = { MachineRemoveResult(restartRequired = true) }
        h.coordinator.confirmRemove("m1", expectedConfirmToken = freshToken, expectedHubGen = 5L)
        h.coordinator.awaitActiveJobsForTest()
        assertEquals(2, h.state.value.machines.size)
        assertTrue(h.state.value.machineManagement.forMachine("m1").restartRequired)

        // Round 7 P2-1: Target displayName change on authoritative roster MUST invalidate outstanding remove confirm token!
        h.coordinator.openRemoveConfirm("m2", expectedHubGen = 5L)
        val outdatedNameToken = h.state.value.machineManagement.removePrompt!!.confirmToken
        h.applyAuthoritativeRosterLocked(listOf(m1.copy(name = "Hub Primary"), m2.copy(name = "Production Mac")))
        assertNull(h.state.value.machineManagement.removePrompt)
        val removeCallsBeforeStaleToken = h.wire.removeCalls.size
        h.coordinator.confirmRemove("m2", expectedConfirmToken = outdatedNameToken, expectedHubGen = 5L)
        assertEquals(removeCallsBeforeStaleToken, h.wire.removeCalls.size)

        // Round 8 P1-1: Contradictory machine manager ownership (pre-confirmation AND pre-dispatch) MUST invalidate
        // outstanding removal confirmation and block dispatch even when id & displayName stay identical!
        val ownedM1 = testMachine("m1", name = "Hub Primary", manager = "manager-a")
        val ownedM2 = testMachine("m2", name = "Production Mac", manager = "manager-a")
        h.applyAuthoritativeRosterLocked(listOf(ownedM1, ownedM2))
        h.coordinator.openRemoveConfirm("m2", expectedHubGen = 5L)
        assertEquals("manager-a", h.state.value.machineManagement.removePrompt?.managerOwner)
        val preConfirmOwnerToken = h.state.value.machineManagement.removePrompt!!.confirmToken
        h.applyAuthoritativeRosterLocked(listOf(ownedM1, ownedM2.copy(manager = "manager-b")))
        assertNull("Ownership change must invalidate removal prompt", h.state.value.machineManagement.removePrompt)
        val removeCallsBeforeOwnerMismatch = h.wire.removeCalls.size
        h.coordinator.confirmRemove("m2", expectedConfirmToken = preConfirmOwnerToken, expectedHubGen = 5L)
        assertEquals(removeCallsBeforeOwnerMismatch, h.wire.removeCalls.size)

        // Pre-dispatch ownership change on a queued lazy removal job MUST also block wire.remove dispatch!
        val pausedDispatcher = StandardTestDispatcher()
        val hPaused = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(ownedM2.copy(manager = "manager-b")),
                hubFeatures = setOf("machine_remove"),
                machineManagement = SpatialMachineManagementState(hubGeneration = 6L),
            ),
            ioDispatcher = pausedDispatcher,
        )
        hPaused.coordinator.openRemoveConfirm("m2", expectedHubGen = 6L)
        val queuedToken = hPaused.state.value.machineManagement.removePrompt!!.confirmToken
        hPaused.coordinator.confirmRemove("m2", expectedConfirmToken = queuedToken, expectedHubGen = 6L)
        // Mutate manager ownership BEFORE the queued coroutine reaches its pre-dispatch check!
        hPaused.applyAuthoritativeRosterLocked(listOf(ownedM2.copy(manager = "manager-c")))
        pausedDispatcher.scheduler.advanceUntilIdle()
        assertTrue("Pre-dispatch manager ownership change must prevent wire.remove", hPaused.wire.removeCalls.isEmpty())
        assertNull(hPaused.state.value.machineManagement.removePrompt)
        assertFalse(hPaused.state.value.machineManagement.forMachine("m2").removing)
        assertEquals(0, hPaused.coordinator.trackedBookkeepingSizeForTest())

        // Live remove returning restartRequired=false DEFERS destructive local eviction until authoritative roster confirmation
        // (protecting federated member_restart removals where the computer remains listed until the member hub restarts!)
        // and reports RemovalRequested (NOT Removed) until authoritative disappearance is confirmed.
        h.wire.removeHandler = { MachineRemoveResult(restartRequired = false) }
        h.coordinator.openRemoveConfirm("m2", expectedHubGen = 5L)
        assertEquals("Production Mac", h.state.value.machineManagement.removePrompt?.displayName)
        assertEquals("manager-b", h.state.value.machineManagement.removePrompt?.managerOwner)
        val m2Token = h.state.value.machineManagement.removePrompt!!.confirmToken
        val changedBeforeRemove = h.machinesChangedGens.size
        h.coordinator.confirmRemove("m2", expectedConfirmToken = m2Token, expectedHubGen = 5L)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertNull(h.state.value.machineManagement.removePrompt)
        assertFalse(h.state.value.machineManagement.forMachine("m2").removing)
        assertEquals(SpatialMachineNoticeKind.RemovalRequested, h.state.value.machineManagement.globalFeedback?.noticeKind)
        assertEquals("DELETE must trigger exactly one follow-up roster refresh", changedBeforeRemove + 1, h.machinesChangedGens.size)
        assertEquals(5L, h.machinesChangedGens.last())
        // Before authoritative roster confirms disappearance (or when member_restart keeps m2 listed), m2 + targets stay intact!
        assertEquals(listOf("m1", "m2"), h.state.value.machines.map { it.id })
        assertEquals("m2", h.state.value.selectedMachineFilterId)
        assertEquals("m2", h.state.value.activeRemoteScreenMachineId)
        assertTrue("m2" in h.state.value.remoteScreenTargets)

        // Authoritative follow-up roster STILL containing m2 (member_restart case) retains m2, remote screen targets,
        // and keeps RemovalRequested (never falsely upgrading to Removed)!
        h.applyAuthoritativeRosterLocked(listOf(ownedM1, ownedM2.copy(manager = "manager-b")))
        assertEquals(listOf("m1", "m2"), h.state.value.machines.map { it.id })
        assertEquals("m2", h.state.value.selectedMachineFilterId)
        assertTrue("m2" in h.state.value.remoteScreenTargets)
        assertEquals(SpatialMachineNoticeKind.RemovalRequested, h.state.value.machineManagement.globalFeedback?.noticeKind)

        // Authoritative roster confirming m2 disappeared cleanly evicts m2, filter, remote screen target & management row,
        // upgrades RemovalRequested -> Removed, and clears pending removal bookkeeping!
        h.applyAuthoritativeRosterLocked(listOf(ownedM1))
        assertEquals(listOf("m1"), h.state.value.machines.map { it.id })
        assertNull(h.state.value.selectedMachineFilterId)
        assertNull(h.state.value.activeRemoteScreenMachineId)
        assertFalse("m2" in h.state.value.remoteScreenTargets)
        assertFalse("m2" in h.state.value.machineManagement.byMachine)
        assertEquals(SpatialMachineNoticeKind.Removed, h.state.value.machineManagement.globalFeedback?.noticeKind)
        assertEquals(0, h.coordinator.trackedBookkeepingSizeForTest())

        // Round 8 P2-2: Event-first removal after DELETE dispatch publishes Removed immediately and discards late HTTP result!
        val m3 = testMachine("m3", name = "Event First Mac")
        h.applyAuthoritativeRosterLocked(listOf(ownedM1, m3))
        h.coordinator.dismissGlobalFeedback(expectedHubGen = 5L)
        val deleteDispatched = CompletableDeferred<Unit>()
        val releaseDelete = CompletableDeferred<Unit>()
        h.wire.removeHandler = {
            deleteDispatched.complete(Unit)
            withContext(NonCancellable) { timed { releaseDelete.await() } }
            MachineRemoveResult(restartRequired = false)
        }
        h.coordinator.openRemoveConfirm("m3", expectedHubGen = 5L)
        val m3Token = h.state.value.machineManagement.removePrompt!!.confirmToken
        h.coordinator.confirmRemove("m3", expectedConfirmToken = m3Token, expectedHubGen = 5L)
        timed { deleteDispatched.await() }
        val deleteJob = h.coordinator.activeTrackedJobsSnapshotForTest().single()
        // Authoritative MachinesEvent removes m3 BEFORE HTTP DELETE finishes!
        h.applyAuthoritativeRosterLocked(listOf(ownedM1))
        assertEquals(SpatialMachineNoticeKind.Removed, h.state.value.machineManagement.globalFeedback?.noticeKind)
        assertNull(h.state.value.machineManagement.removePrompt)
        // Late HTTP DELETE completion must not regress notice back to RemovalRequested or leak bookkeeping!
        releaseDelete.complete(Unit)
        timed { deleteJob.join() }
        assertEquals(SpatialMachineNoticeKind.Removed, h.state.value.machineManagement.globalFeedback?.noticeKind)
        assertEquals(0, h.coordinator.trackedBookkeepingSizeForTest())
    }

    @Test
    fun boundedBookkeeping_removalSameIdReappearanceLateRejectionAndChurnStayZeroAfterTurnover() = runBlocking {
        val m1 = testMachine("m-churn", name = "Churn Box")
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1),
                machineManagement = SpatialMachineManagementState(hubGeneration = 11L),
            ),
        )

        // 1) Start a slow GET /herdr on "m-churn" whose wire call returns non-cancellably (so it actually
        // reaches the coordinator's post-wire activeHerdrReqByMachine[cleanId] != reqId guard AND its finally
        // block despite job cancellation), remove "m-churn", reappear "m-churn", and launch a REPLACEMENT
        // loadHerdr on the reappeared ID before releasing the old call!
        val oldEntered = CompletableDeferred<Unit>()
        val releaseOld = CompletableDeferred<Unit>()
        val newEntered = CompletableDeferred<Unit>()
        val releaseNew = CompletableDeferred<Unit>()
        val herdrCallNum = AtomicInteger(0)
        h.wire.herdrHandler = {
            if (herdrCallNum.incrementAndGet() == 1) {
                oldEntered.complete(Unit)
                withContext(NonCancellable) { timed { releaseOld.await() } }
                HerdrState(autostart = false, running = false, known = true)
            } else {
                newEntered.complete(Unit)
                timed { releaseNew.await() }
                HerdrState(autostart = true, running = true, known = true)
            }
        }
        h.coordinator.loadHerdr("m-churn", forceRefresh = true, expectedHubGen = 11L)
        timed { oldEntered.await() }
        val oldJob = h.coordinator.activeTrackedJobsSnapshotForTest().single()
        h.applyAuthoritativeRosterLocked(emptyList())
        assertEquals(0, h.coordinator.trackedBookkeepingSizeForTest())

        // Same-ID reappearance + live replacement request while the old call is still finishing!
        h.applyAuthoritativeRosterLocked(listOf(m1))
        h.coordinator.loadHerdr("m-churn", forceRefresh = true, expectedHubGen = 11L)
        timed { newEntered.await() }
        assertTrue(h.state.value.machineManagement.forMachine("m-churn").herdrLoading)
        assertEquals(2, h.coordinator.trackedBookkeepingSizeForTest())

        // Release old call FIRST and join oldJob deterministically -> stale running=false MUST NOT overwrite
        // state, AND old finally MUST NOT clear the replacement's herdrLoading flag or active bookkeeping!
        releaseOld.complete(Unit)
        timed { oldJob.join() }
        assertNull(h.state.value.machineManagement.forMachine("m-churn").herdr)
        assertTrue(h.state.value.machineManagement.forMachine("m-churn").herdrLoading)
        assertEquals(2, h.coordinator.trackedBookkeepingSizeForTest())

        // Now release replacement request -> commits running=true and returns bookkeeping cleanly to 0!
        releaseNew.complete(Unit)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertEquals(true, h.state.value.machineManagement.forMachine("m-churn").herdr?.running)
        assertFalse(h.state.value.machineManagement.forMachine("m-churn").herdrLoading)
        assertEquals(0, h.coordinator.trackedBookkeepingSizeForTest())

        // 2) Turnover across 25 distinct machines with herdr + launchers + quota calls -> bookkeeping returns cleanly to 0!
        h.wire.herdrHandler = { HerdrState(autostart = true, running = true, known = true) }
        h.wire.launchersHandler = { listOf(AgentLauncher(name = "claude")) }
        h.wire.launcherQuotaHandler = { mid, _, _ -> LauncherQuotaAnswer(machine = mid, quota = LauncherQuota(gateway = "gw")) }
        for (i in 0 until 25) {
            val mid = "ephemeral-$i"
            h.applyAuthoritativeRosterLocked(listOf(testMachine(mid, name = "Box $i")))
            h.coordinator.loadMachineRuntime(mid, forceRefresh = true, expectedHubGen = 11L)
            h.coordinator.awaitActiveJobsForTest()
            h.coordinator.loadLauncherQuota(mid, "claude", forceRefresh = false, expectedHubGen = 11L)
            h.coordinator.awaitActiveJobsForTest()
        }
        h.applyAuthoritativeRosterLocked(emptyList())
        assertEquals(0, h.coordinator.trackedBookkeepingSizeForTest())
        assertTrue(h.state.value.machineManagement.byMachine.isEmpty())

        synchronized(h.lock) { h.coordinator.clearLocked() }
        assertEquals(0, h.coordinator.trackedBookkeepingSizeForTest())
    }

    @Test
    fun demoMode_supportsFullLocalizedMachineManagementLifecycleOffline() {
        val m1 = testMachine("studio", name = "Mac Studio", online = true, os = "darwin")
        val m2 = testMachine("linux-box", name = "Linux Box", online = true, os = "linux")
        val customDemoStrings = SpatialMachineDemoStrings(
            outdatedHint = "建议更新",
            usageToday = "今日",
            windowFiveHour = "5 小时窗口",
            windowMonthlyBudget = "月度预算",
            windowWeeklyQuota = "每周额度",
            poolHealthyDetail = "容量充足",
        )
        val state = MutableStateFlow(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                machines = listOf(m1, m2),
                machineManagement = SpatialMachineManagementState(hubGeneration = 1L),
            ),
        )
        val coord = SpatialMachineManagementCoordinator(
            hubStorageLock = Any(),
            state = state,
            defaultScope = TestScope(StandardTestDispatcher()),
            currentGenLocked = { 1L },
            activeScopeLocked = { null },
            activeLiveConnectionLocked = { null },
            activeDemoHubLocked = { null },
            demoStringsProvider = { customDemoStrings },
        )

        coord.toggleGatewayQuotas(expectedHubGen = 1L)
        assertTrue(state.value.machineManagement.gatewayQuotas.expanded)
        assertEquals("今日", state.value.machineManagement.gatewayQuotas.gateways.first().quota?.usage?.first()?.label)
        assertEquals("5 小时窗口", state.value.machineManagement.gatewayQuotas.gateways.first().quota?.budget?.first()?.label)

        coord.loadMachineRuntime("linux-box", expectedHubGen = 1L)
        val linuxDetail = state.value.machineManagement.forMachine("linux-box")
        assertEquals(false, linuxDetail.herdr?.running)
        assertEquals("建议更新", linuxDetail.launchers.first { it.name == "codex" }.health?.error)

        coord.startHerdr("linux-box", expectedHubGen = 1L)
        assertEquals(true, state.value.machineManagement.forMachine("linux-box").herdr?.running)

        coord.openRename("linux-box", expectedHubGen = 1L)
        coord.submitRename("linux-box", overrideName = "Build Rig", expectedHubGen = 1L)
        assertEquals("Build Rig", state.value.machines.first { it.id == "linux-box" }.name)

        // Round 8 P2-5: Demo reconnect and deploy publish completed, non-contradictory feedback.
        state.value = state.value.copy(
            machines = state.value.machines.map { if (it.id == "linux-box") it.copy(online = false) else it },
        )
        coord.reconnectMachine("linux-box", expectedHubGen = 1L)
        assertTrue(state.value.machines.first { it.id == "linux-box" }.online)
        assertEquals(SpatialMachineNoticeKind.Reconnected, state.value.machineManagement.forMachine("linux-box").feedback?.noticeKind)

        coord.deployMachine("studio", expectedHubGen = 1L)
        assertEquals(SpatialMachineNoticeKind.DeployCompleted, state.value.machineManagement.forMachine("studio").feedback?.noticeKind)

        // Primary "studio" demo computer returns restartRequired=true; secondary evicts cleanly.
        coord.openRemoveConfirm("studio", expectedHubGen = 1L)
        coord.confirmRemove("studio", state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = 1L)
        assertTrue(state.value.machineManagement.forMachine("studio").restartRequired)
        assertEquals(2, state.value.machines.size)

        coord.openRemoveConfirm("linux-box", expectedHubGen = 1L)
        coord.confirmRemove("linux-box", state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = 1L)
        assertEquals(listOf("studio"), state.value.machines.map { it.id })
        assertEquals(SpatialMachineNoticeKind.Removed, state.value.machineManagement.globalFeedback?.noticeKind)
    }

    @Test
    fun reversedEventBeforeCompletion_neverPublishesContradictedNoticesAndManualMachinesRefreshRecoversRoster() = runBlocking {
        // Round 8 P2-1: Authoritative roster arrives BEFORE late action completions for startHerdr, reconnect, and deploy.
        val m1 = testMachine("m1", name = "Studio", online = true)
        val m2 = testMachine("m2", name = "Offline Box", online = false)
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1, m2),
                machineManagement = SpatialMachineManagementState(hubGeneration = 12L),
            ),
        )

        // 1) startHerdr in flight -> roster marks m1 offline -> late startHerdr(running=true) must NOT publish HerdrStarted or running=true!
        val herdrEntered = CompletableDeferred<Unit>()
        val releaseHerdr = CompletableDeferred<Unit>()
        h.wire.startHerdrHandler = {
            herdrEntered.complete(Unit)
            timed { releaseHerdr.await() }
            HerdrState(autostart = true, running = true, known = true)
        }
        h.coordinator.startHerdr("m1", expectedHubGen = 12L)
        timed { herdrEntered.await() }
        h.applyAuthoritativeRosterLocked(listOf(m1.copy(online = false), m2))
        releaseHerdr.complete(Unit)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertNull(h.state.value.machineManagement.forMachine("m1").herdr)
        assertNull(h.state.value.machineManagement.forMachine("m1").feedback)

        // 2) reconnect in flight -> roster marks m2 online -> late reconnect success publishes Reconnected (NOT Reconnecting)!
        val reconnectEntered = CompletableDeferred<Unit>()
        val releaseReconnect = CompletableDeferred<Unit>()
        h.wire.reconnectHandler = {
            reconnectEntered.complete(Unit)
            timed { releaseReconnect.await() }
        }
        h.coordinator.reconnectMachine("m2", expectedHubGen = 12L)
        timed { reconnectEntered.await() }
        h.applyAuthoritativeRosterLocked(listOf(m1.copy(online = false), m2.copy(online = true)))
        releaseReconnect.complete(Unit)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertEquals(SpatialMachineNoticeKind.Reconnected, h.state.value.machineManagement.forMachine("m2").feedback?.noticeKind)

        // 3) deploy in flight -> roster reports deployError with deploying=false -> late deploy success must NOT publish DeployStarted!
        val deployEntered = CompletableDeferred<Unit>()
        val releaseDeploy = CompletableDeferred<Unit>()
        h.wire.deployHandler = {
            deployEntered.complete(Unit)
            timed { releaseDeploy.await() }
        }
        h.coordinator.deployMachine("m2", expectedHubGen = 12L)
        timed { deployEntered.await() }
        h.applyAuthoritativeRosterLocked(
            listOf(m1.copy(online = false), m2.copy(online = true, deploying = false, deployError = "checksum mismatch")),
        )
        releaseDeploy.complete(Unit)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertNull(
            "Late deploy success after deployError must NOT publish DeployStarted",
            h.state.value.machineManagement.forMachine("m2").feedbackByOwner[persona.spacepro.state.SpatialMachineFeedbackOwner.Deploy],
        )
        assertEquals(
            "Independent Reconnected notice for online m2 must remain preserved",
            SpatialMachineNoticeKind.Reconnected,
            h.state.value.machineManagement.forMachine("m2").feedback?.noticeKind,
        )
        assertEquals(0, h.coordinator.trackedBookkeepingSizeForTest())

        // Round 8 P2-3 + Round 9 P1-2: Manual Machines toolbar refresh triggers generation-fenced roster refresh
        // when online, and suppresses ALL branches (snapshot, gateway quotas, parity) when revoked — even with a
        // retained live OkHttpHubConnection & coroutine scope!
        val controller = SpatialAppController()
        val refreshGens = CopyOnWriteArrayList<Long>()
        val wire = FakeWire()
        controller.machineManagementWireOverrideForTest = wire
        controller.snapshotRefreshOverrideForTest = { gen, _ -> refreshGens += gen }
        val liveConn = persona.core.hub.OkHttpHubConnection(
            config = persona.core.hub.HubConnectionConfig(
                hubId = "hub-1",
                fingerprint = null,
                token = "tok",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = persona.core.hub.HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        val testHubScope = TestScope(StandardTestDispatcher())
        try {
            controller.mutateStateForTest {
                it.copy(
                    workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                    machines = listOf(m1),
                    machineManagement = it.machineManagement.copy(
                        gatewayQuotas = it.machineManagement.gatewayQuotas.copy(expanded = true),
                    ),
                )
            }
            val liveGen = controller.state.value.machineManagement.hubGeneration
            // Stale generation is ignored across all branches.
            controller.refreshMachinesWorkbench(expectedHubGen = liveGen + 99L)
            assertTrue(refreshGens.isEmpty())
            assertEquals(0, wire.gatewayQuotasCallCount.get())
            // Current live generation triggers snapshot refresh!
            controller.refreshMachinesWorkbench(expectedHubGen = liveGen)
            controller.awaitMachineManagementJobsForTest()
            assertEquals(listOf(liveGen), refreshGens.toList())
            // Revoked mode WITH retained live connection + hub scope triggers ZERO snapshot, gateway quota, or parity work!
            synchronized(controller.runtimeForTest().hubStorageLock) {
                controller.runtimeForTest().activeLiveConnection = liveConn
                controller.runtimeForTest().hubCoroutineScope = testHubScope
            }
            controller.mutateStateForTest {
                it.copy(
                    workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Revoked),
                    hubParity = it.hubParity.copy(loading = false),
                )
            }
            val gwCallsBeforeRevoked = wire.gatewayQuotasCallCount.get()
            controller.refreshMachinesWorkbench(expectedHubGen = liveGen)
            assertEquals(1, refreshGens.size)
            assertEquals(gwCallsBeforeRevoked, wire.gatewayQuotasCallCount.get())
            assertFalse("Revoked Machines refresh must not start parity loading", controller.state.value.hubParity.loading)
        } finally {
            synchronized(controller.runtimeForTest().hubStorageLock) {
                controller.runtimeForTest().activeLiveConnection = null
                controller.runtimeForTest().hubCoroutineScope = null
            }
            liveConn.close()
        }
    }

    @Test
    fun round9Hardening_ownershipReassignmentOfflineHerdrPreHydrationQuotasConcurrentRemovalsAndLiveDeployCompletion() = runBlocking {
        // 1) Round 9 P1-1: Manager ownership reassignment cancels queued deploy/reconnect/startHerdr/rename/runtime
        // mutations on a paused dispatcher AND drops cached launchers, quotas, and restartRequired!
        val paused = StandardTestDispatcher()
        val m1A = testMachine("m1", name = "Shared Box", online = true, manager = "manager-a")
        val hPaused = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
                hubFeatures = setOf("machine_rename", "machine_remove"),
                machineManagement = SpatialMachineManagementState(
                    hubGeneration = 20L,
                    byMachine = mapOf(
                        "m1" to persona.spacepro.state.SpatialMachineDetailManagementState(
                            herdr = HerdrState(autostart = true, running = true, known = true),
                            launchers = listOf(AgentLauncher(name = "claude")),
                            launchersLoaded = true,
                            quotaByLauncher = mapOf(
                                "claude" to persona.spacepro.state.SpatialLauncherQuotaState(
                                    answer = LauncherQuotaAnswer(machine = "m1", quota = LauncherQuota(gateway = "gw-a")),
                                ),
                            ),
                            restartRequired = true,
                            observedManagerOwner = "manager-a",
                            ownerTracked = true,
                        ),
                    ),
                ),
            ),
            ioDispatcher = paused,
        )
        hPaused.coordinator.deployMachine("m1", expectedHubGen = 20L)
        hPaused.coordinator.reconnectMachine("m1", expectedHubGen = 20L)
        hPaused.coordinator.startHerdr("m1", expectedHubGen = 20L)
        hPaused.coordinator.openRename("m1", expectedHubGen = 20L)
        hPaused.coordinator.submitRename("m1", overrideName = "Reassigned Rename", expectedHubGen = 20L)
        // Reassign m1 to manager-b BEFORE queued jobs dispatch!
        hPaused.applyAuthoritativeRosterLocked(listOf(m1A.copy(manager = "manager-b")))
        paused.scheduler.advanceUntilIdle()
        assertTrue(hPaused.wire.deployCalls.isEmpty())
        assertTrue(hPaused.wire.reconnectCalls.isEmpty())
        assertTrue(hPaused.wire.startHerdrCalls.isEmpty())
        assertTrue(hPaused.wire.renameCalls.isEmpty())
        assertFalse("Cached state including quotas and restartRequired must drop on reassignment", "m1" in hPaused.state.value.machineManagement.byMachine)
        assertNull(hPaused.state.value.machineManagement.renameDraft)
        assertEquals(0, hPaused.coordinator.trackedBookkeepingSizeForTest())

        // 2) Round 9 P2-1: Delayed non-cancellable GET /herdr returning running=true after machine goes offline
        // must NEVER populate running=true, and previously cached running=true is invalidated on offline transition!
        val h = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
                hubFeatures = setOf("machine_remove"),
                machineManagement = SpatialMachineManagementState(hubGeneration = 21L),
            ),
        )
        h.wire.herdrHandler = { HerdrState(autostart = true, running = true, known = true) }
        h.coordinator.loadHerdr("m1", forceRefresh = true, expectedHubGen = 21L)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertEquals(true, h.state.value.machineManagement.forMachine("m1").herdr?.running)

        val getEntered = CompletableDeferred<Unit>()
        val releaseGet = CompletableDeferred<Unit>()
        h.wire.herdrHandler = {
            getEntered.complete(Unit)
            withContext(NonCancellable) { timed { releaseGet.await() } }
            HerdrState(autostart = true, running = true, known = true)
        }
        h.coordinator.loadHerdr("m1", forceRefresh = true, expectedHubGen = 21L)
        timed { getEntered.await() }
        val getJob = h.coordinator.activeTrackedJobsSnapshotForTest().single()
        h.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = false)))
        assertNull("Cached running=true Herdr must be invalidated when computer goes offline", h.state.value.machineManagement.forMachine("m1").herdr)
        releaseGet.complete(Unit)
        timed { getJob.join() }
        assertNull("Delayed GET /herdr(running=true) must not restore Running on offline computer", h.state.value.machineManagement.forMachine("m1").herdr)

        // 3) Round 9 P2-2: Gateway quotas expanded BEFORE roster hydration must NOT stay permanently cached empty!
        val hPre = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = emptyList(),
                machineManagement = SpatialMachineManagementState(hubGeneration = 22L),
            ),
        )
        hPre.wire.gatewayQuotasHandler = {
            listOf(LauncherQuotaAnswer(machine = "m1", quota = LauncherQuota(gateway = "anthropic")))
        }
        hPre.coordinator.toggleGatewayQuotas(expectedHubGen = 22L)
        timed { hPre.coordinator.awaitActiveJobsForTest() }
        assertTrue(hPre.state.value.machineManagement.gatewayQuotas.gateways.isEmpty())
        assertFalse("Pre-hydration filtered result must not lock loaded=true", hPre.state.value.machineManagement.gatewayQuotas.loaded)
        // Authoritative roster introduces m1 -> collapse & reopen automatically reloads and shows m1!
        hPre.applyAuthoritativeRosterLocked(listOf(m1A))
        hPre.coordinator.toggleGatewayQuotas(expectedHubGen = 22L) // collapse
        hPre.coordinator.toggleGatewayQuotas(expectedHubGen = 22L) // reopen
        timed { hPre.coordinator.awaitActiveJobsForTest() }
        assertEquals(listOf("m1"), hPre.state.value.machineManagement.gatewayQuotas.gateways.map { it.machine })
        assertTrue(hPre.state.value.machineManagement.gatewayQuotas.loaded)

        // 4) Round 9 P2-3: Event-first removal of B while A is still pending (member_restart) preserves RemovalRequested!
        val mA = testMachine("mA", name = "Node A")
        val mB = testMachine("mB", name = "Node B")
        h.applyAuthoritativeRosterLocked(listOf(mA, mB))
        h.wire.removeHandler = { MachineRemoveResult(restartRequired = false) }
        h.coordinator.openRemoveConfirm("mA", expectedHubGen = 21L)
        h.coordinator.confirmRemove("mA", h.state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = 21L)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertEquals(SpatialMachineNoticeKind.RemovalRequested, h.state.value.machineManagement.globalFeedback?.noticeKind)

        val bDispatched = CompletableDeferred<Unit>()
        val releaseB = CompletableDeferred<Unit>()
        h.wire.removeHandler = {
            bDispatched.complete(Unit)
            withContext(NonCancellable) { timed { releaseB.await() } }
            MachineRemoveResult(restartRequired = false)
        }
        h.coordinator.openRemoveConfirm("mB", expectedHubGen = 21L)
        h.coordinator.confirmRemove("mB", h.state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = 21L)
        timed { bDispatched.await() }
        val bJob = h.coordinator.activeTrackedJobsSnapshotForTest().single()
        // Event removes mB while mA is STILL listed -> notice MUST stay RemovalRequested (not falsely Removed)!
        h.applyAuthoritativeRosterLocked(listOf(mA))
        assertEquals(SpatialMachineNoticeKind.RemovalRequested, h.state.value.machineManagement.globalFeedback?.noticeKind)
        releaseB.complete(Unit)
        timed { bJob.join() }
        assertEquals(SpatialMachineNoticeKind.RemovalRequested, h.state.value.machineManagement.globalFeedback?.noticeKind)
        // Once mA also disappears -> notice upgrades cleanly to Removed and bookkeeping hits 0!
        h.applyAuthoritativeRosterLocked(emptyList())
        assertEquals(SpatialMachineNoticeKind.Removed, h.state.value.machineManagement.globalFeedback?.noticeKind)
        assertEquals(0, h.coordinator.trackedBookkeepingSizeForTest())

        // 5) Round 9 P2-4: Live deploy observing deploying=true -> deploying=false (no error) reconciles DeployStarted -> DeployCompleted!
        val mDeploy = testMachine("mD", name = "Deploy Box", online = true, deploying = false)
        h.applyAuthoritativeRosterLocked(listOf(mDeploy))
        h.wire.deployHandler = {}
        h.coordinator.deployMachine("mD", expectedHubGen = 21L)
        timed { h.coordinator.awaitActiveJobsForTest() }
        assertEquals(SpatialMachineNoticeKind.DeployStarted, h.state.value.machineManagement.forMachine("mD").feedback?.noticeKind)
        h.applyAuthoritativeRosterLocked(listOf(mDeploy.copy(deploying = true, deployPhase = "transferring")))
        assertEquals(SpatialMachineNoticeKind.DeployStarted, h.state.value.machineManagement.forMachine("mD").feedback?.noticeKind)
        h.applyAuthoritativeRosterLocked(listOf(mDeploy.copy(deploying = false, deployPhase = null, deployError = null)))
        assertEquals(SpatialMachineNoticeKind.DeployCompleted, h.state.value.machineManagement.forMachine("mD").feedback?.noticeKind)
        assertEquals(0, h.coordinator.trackedBookkeepingSizeForTest())
    }

    @Test
    fun round10Hardening_staleUiOwnerAdmissionOfflineOnlineHerdrGatewayReassignRemovalOwnerAndInFlightDeployCycle() = runBlocking {
        // 1) Round 10 P1-1: Stale UI callbacks carrying rendered owner "manager-a" MUST be rejected at admission
        // after authoritative roster reassigns m1 to "manager-b" (even when no pre-stamped detail row exists)!
        val m1B = testMachine("m1", name = "Shared Box", online = true, manager = "manager-b")
        val h1 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1B),
                hubFeatures = setOf("machine_rename", "machine_remove"),
                machineManagement = SpatialMachineManagementState(hubGeneration = 30L),
            ),
        )
        h1.coordinator.deployMachine("m1", expectedHubGen = 30L, expectedManagerOwner = "manager-a")
        h1.coordinator.reconnectMachine("m1", expectedHubGen = 30L, expectedManagerOwner = "manager-a")
        h1.coordinator.startHerdr("m1", expectedHubGen = 30L, expectedManagerOwner = "manager-a")
        h1.coordinator.loadMachineRuntime("m1", forceRefresh = true, expectedHubGen = 30L, expectedManagerOwner = "manager-a")
        h1.coordinator.openRename("m1", expectedHubGen = 30L, expectedManagerOwner = "manager-a")
        h1.coordinator.openRemoveConfirm("m1", expectedHubGen = 30L, expectedManagerOwner = "manager-a")
        timed { h1.coordinator.awaitActiveJobsForTest() }
        assertTrue(h1.wire.deployCalls.isEmpty())
        assertTrue(h1.wire.reconnectCalls.isEmpty())
        assertTrue(h1.wire.startHerdrCalls.isEmpty())
        assertTrue(h1.wire.herdrCalls.isEmpty())
        assertTrue(h1.wire.launchersCalls.isEmpty())
        assertNull(h1.state.value.machineManagement.renameDraft)
        assertNull(h1.state.value.machineManagement.removePrompt)
        // Matching rendered owner "manager-b" IS admitted cleanly!
        h1.coordinator.deployMachine("m1", expectedHubGen = 30L, expectedManagerOwner = "manager-b")
        timed { h1.coordinator.awaitActiveJobsForTest() }
        assertEquals(listOf("m1"), h1.wire.deployCalls.toList())

        // 2) Round 10 P2-1: Non-cancellable GET /herdr returning running=true after offline -> online bounce
        // without starting a replacement request MUST STILL be rejected because offline removed its request ID!
        val h2 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1B),
                machineManagement = SpatialMachineManagementState(hubGeneration = 31L),
            ),
        )
        val getEntered = CompletableDeferred<Unit>()
        val releaseGet = CompletableDeferred<Unit>()
        h2.wire.herdrHandler = {
            getEntered.complete(Unit)
            withContext(NonCancellable) { timed { releaseGet.await() } }
            HerdrState(autostart = true, running = true, known = true)
        }
        h2.coordinator.loadHerdr("m1", forceRefresh = true, expectedHubGen = 31L, expectedManagerOwner = "manager-b")
        timed { getEntered.await() }
        val oldHerdrJob = h2.coordinator.activeTrackedJobsSnapshotForTest().single()
        // Transition offline AND back online BEFORE releasing the stale GET!
        h2.applyAuthoritativeRosterLocked(listOf(m1B.copy(online = false)))
        assertEquals(0, h2.coordinator.trackedBookkeepingSizeForTest())
        h2.applyAuthoritativeRosterLocked(listOf(m1B.copy(online = true)))
        releaseGet.complete(Unit)
        timed { oldHerdrJob.join() }
        assertNull(
            "Offline transition must unconditionally clear activeHerdrReqByMachine so offline->online bounce still rejects stale GET",
            h2.state.value.machineManagement.forMachine("m1").herdr,
        )

        // 3) Round 10 P2-2: Same-ID gateway quota manager reassignment invalidates BOTH cached AND in-flight
        // gateway quotas even when byMachine is completely empty (card never expanded)!
        val m1A = testMachine("m1", name = "Shared Box", online = true, manager = "manager-a")
        val h3 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
                machineManagement = SpatialMachineManagementState(hubGeneration = 32L),
            ),
        )
        assertTrue(h3.state.value.machineManagement.byMachine.isEmpty())
        h3.wire.gatewayQuotasHandler = {
            listOf(
                LauncherQuotaAnswer(machine = "m1", quota = LauncherQuota(gateway = "gw-manager-a")),
                LauncherQuotaAnswer(machine = null, quota = LauncherQuota(gateway = "hub-shared")),
            )
        }
        h3.coordinator.toggleGatewayQuotas(expectedHubGen = 32L)
        timed { h3.coordinator.awaitActiveJobsForTest() }
        assertEquals(listOf("m1", null), h3.state.value.machineManagement.gatewayQuotas.gateways.map { it.machine })

        val gwEntered = CompletableDeferred<Unit>()
        val releaseGw = CompletableDeferred<Unit>()
        h3.wire.gatewayQuotasHandler = {
            gwEntered.complete(Unit)
            withContext(NonCancellable) { timed { releaseGw.await() } }
            listOf(LauncherQuotaAnswer(machine = "m1", quota = LauncherQuota(gateway = "stale-a")))
        }
        h3.coordinator.refreshGatewayQuotas(forceRefresh = true, expectedHubGen = 32L)
        timed { gwEntered.await() }
        val staleGwJob = h3.coordinator.activeTrackedJobsSnapshotForTest().single()
        // Reassign m1 from manager-a -> manager-b with byMachine STILL empty!
        assertTrue(h3.state.value.machineManagement.byMachine.isEmpty())
        h3.applyAuthoritativeRosterLocked(listOf(m1A.copy(manager = "manager-b")))
        assertEquals(listOf<String?>(null), h3.state.value.machineManagement.gatewayQuotas.gateways.map { it.machine })
        assertFalse(h3.state.value.machineManagement.gatewayQuotas.loaded)
        releaseGw.complete(Unit)
        timed { staleGwJob.join() }
        assertEquals(listOf<String?>(null), h3.state.value.machineManagement.gatewayQuotas.gateways.map { it.machine })
        assertEquals(0, h3.coordinator.trackedBookkeepingSizeForTest())

        // 4) Round 10 P2-3: Removal without prior runtime row stamps owner so restartRequired=true drops on reassignment,
        // and pending RemovalRequested bound to owner A clears cleanly when m1 is reassigned to B!
        val h4 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
                hubFeatures = setOf("machine_remove"),
                machineManagement = SpatialMachineManagementState(hubGeneration = 33L),
            ),
        )
        assertTrue(h4.state.value.machineManagement.byMachine.isEmpty())
        h4.wire.removeHandler = { MachineRemoveResult(restartRequired = true) }
        h4.coordinator.openRemoveConfirm("m1", expectedHubGen = 33L, expectedManagerOwner = "manager-a")
        h4.coordinator.confirmRemove("m1", h4.state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = 33L)
        timed { h4.coordinator.awaitActiveJobsForTest() }
        assertTrue(h4.state.value.machineManagement.forMachine("m1").restartRequired)
        h4.applyAuthoritativeRosterLocked(listOf(m1A.copy(manager = "manager-b")))
        assertFalse(
            "restartRequired created without prior detail row must NOT leak across manager reassignment",
            h4.state.value.machineManagement.forMachine("m1").restartRequired,
        )

        // Pending removal (restartRequired=false) on manager-b must NOT linger onto manager-c after reassignment!
        h4.wire.removeHandler = { MachineRemoveResult(restartRequired = false) }
        h4.coordinator.openRemoveConfirm("m1", expectedHubGen = 33L, expectedManagerOwner = "manager-b")
        h4.coordinator.confirmRemove("m1", h4.state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = 33L)
        timed { h4.coordinator.awaitActiveJobsForTest() }
        assertEquals(SpatialMachineNoticeKind.RemovalRequested, h4.state.value.machineManagement.globalFeedback?.noticeKind)
        h4.applyAuthoritativeRosterLocked(listOf(m1A.copy(manager = "manager-c")))
        assertNull(
            "Pending removal bound to manager-b must clear when m1 is reassigned to manager-c",
            h4.state.value.machineManagement.globalFeedback,
        )
        assertEquals(0, h4.coordinator.trackedBookkeepingSizeForTest())

        // 5) Round 10 P2-4: Both deploying=true AND deploying=false (no error) arriving BEFORE deploy HTTP POST returns
        // MUST publish DeployCompleted (never regressing to DeployStarted)!
        val mDep = testMachine("mDep", name = "Fast Deploy", online = true, deploying = false, manager = "manager-a")
        val h5 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(mDep),
                machineManagement = SpatialMachineManagementState(hubGeneration = 34L),
            ),
        )
        val deployEntered = CompletableDeferred<Unit>()
        val releaseDeploy = CompletableDeferred<Unit>()
        h5.wire.deployHandler = {
            deployEntered.complete(Unit)
            timed { releaseDeploy.await() }
        }
        h5.coordinator.deployMachine("mDep", expectedHubGen = 34L, expectedManagerOwner = "manager-a")
        timed { deployEntered.await() }
        h5.applyAuthoritativeRosterLocked(listOf(mDep.copy(deploying = true, deployPhase = "transferring")))
        h5.applyAuthoritativeRosterLocked(listOf(mDep.copy(deploying = false, deployPhase = null, deployError = null)))
        releaseDeploy.complete(Unit)
        timed { h5.coordinator.awaitActiveJobsForTest() }
        assertEquals(
            SpatialMachineNoticeKind.DeployCompleted,
            h5.state.value.machineManagement.forMachine("mDep").feedback?.noticeKind,
        )
        assertEquals(0, h5.coordinator.trackedBookkeepingSizeForTest())

        // 6) Round 10 P2-5: Direct generation & revocation fences inside refreshHubParity / SpatialParityCoordinator!
        val controller = SpatialAppController()
        val liveConn = persona.core.hub.OkHttpHubConnection(
            config = persona.core.hub.HubConnectionConfig(
                hubId = "hub-1",
                fingerprint = null,
                token = "tok",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = persona.core.hub.HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        val pausedScope = TestScope(StandardTestDispatcher())
        try {
            controller.mutateStateForTest {
                it.copy(
                    workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                    hubParity = it.hubParity.copy(loading = false),
                )
            }
            val currentGen = controller.state.value.machineManagement.hubGeneration
            synchronized(controller.runtimeForTest().hubStorageLock) {
                controller.runtimeForTest().activeLiveConnection = liveConn
                controller.runtimeForTest().hubCoroutineScope = pausedScope
            }
            // Stale generation passed directly to refreshHubParity MUST NOT start parity loading on new hub!
            controller.refreshHubParity(automatic = false, expectedHubGen = currentGen + 42L)
            assertFalse("Stale expectedHubGen must block refreshHubParity", controller.state.value.hubParity.loading)
            // Revocation directly before refreshHubParity MUST ALSO block parity loading!
            controller.mutateStateForTest {
                it.copy(workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Revoked))
            }
            controller.refreshHubParity(automatic = false, expectedHubGen = currentGen)
            assertFalse("Revoked live connection must block refreshHubParity", controller.state.value.hubParity.loading)
        } finally {
            synchronized(controller.runtimeForTest().hubStorageLock) {
                controller.runtimeForTest().activeLiveConnection = null
                controller.runtimeForTest().hubCoroutineScope = null
            }
            liveConn.close()
        }
    }

    @Test
    fun round11Hardening_renameDraftTokensPreHydrationGatewayReassignOnlineReloadFallbackQuotaResponderPreDispatchDeployAndMidFlightRevocation() = runBlocking {
        // 1) Round 11 P1-1: Retained edit, save, reset-to-ID, and cancel callbacks from A's rename draft token
        // MUST be rejected after reassignment to B and opening B's fresh rename draft!
        val m1A = testMachine("m1", name = "Box A", online = true, manager = "manager-a")
        val h1 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
                hubFeatures = setOf("machine_rename"),
                machineManagement = SpatialMachineManagementState(hubGeneration = 40L),
            ),
        )
        h1.coordinator.openRename("m1", expectedHubGen = 40L, expectedManagerOwner = "manager-a")
        val staleDraftTokenA = h1.state.value.machineManagement.renameDraft!!.draftToken
        assertTrue(staleDraftTokenA > 0L)
        // Reassign m1 to manager-b and open B's rename draft (fresh monotonic token > staleDraftTokenA).
        h1.applyAuthoritativeRosterLocked(listOf(m1A.copy(name = "Box B", manager = "manager-b")))
        assertNull(h1.state.value.machineManagement.renameDraft)
        h1.coordinator.openRename("m1", expectedHubGen = 40L, expectedManagerOwner = "manager-b")
        val freshDraftTokenB = h1.state.value.machineManagement.renameDraft!!.draftToken
        assertTrue(freshDraftTokenB > staleDraftTokenA)
        // Invoke ALL retained callbacks from A with staleDraftTokenA -> ZERO mutation, ZERO dispatch!
        h1.coordinator.updateRenameDraft("m1", "Hijacked", expectedDraftToken = staleDraftTokenA, expectedHubGen = 40L)
        assertEquals("Box B", h1.state.value.machineManagement.renameDraft?.draftName)
        h1.coordinator.submitRename("m1", overrideName = "", expectedDraftToken = staleDraftTokenA, expectedHubGen = 40L)
        h1.coordinator.submitRename("m1", overrideName = "Hijacked", expectedDraftToken = staleDraftTokenA, expectedHubGen = 40L)
        h1.coordinator.closeRename(expectedDraftToken = staleDraftTokenA, expectedHubGen = 40L)
        timed { h1.coordinator.awaitActiveJobsForTest() }
        assertTrue("Stale rename draft token must never dispatch wire.rename", h1.wire.renameCalls.isEmpty())
        assertEquals(freshDraftTokenB, h1.state.value.machineManagement.renameDraft?.draftToken)
        // Fresh draft token B succeeds cleanly!
        h1.coordinator.submitRename("m1", overrideName = "Box B Renamed", expectedDraftToken = freshDraftTokenB, expectedHubGen = 40L)
        timed { h1.coordinator.awaitActiveJobsForTest() }
        assertEquals(listOf("m1" to "Box B Renamed"), h1.wire.renameCalls.toList())

        // 2) Round 11 P2-1: Gateway quota request started BEFORE hydration (empty roster) -> hydrate m1/A -> reassign m1/B ->
        // delayed gateway response containing m1's quota MUST NOT be cached as B's data, while hub-wide answer is preserved!
        val h2 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = emptyList(),
                machineManagement = SpatialMachineManagementState(hubGeneration = 41L),
            ),
        )
        val gwEntered = CompletableDeferred<Unit>()
        val releaseGw = CompletableDeferred<Unit>()
        h2.wire.gatewayQuotasHandler = {
            gwEntered.complete(Unit)
            timed { releaseGw.await() }
            listOf(
                LauncherQuotaAnswer(machine = "m1", quota = LauncherQuota(gateway = "gw-from-A")),
                LauncherQuotaAnswer(machine = null, quota = LauncherQuota(gateway = "hub-wide")),
            )
        }
        h2.coordinator.toggleGatewayQuotas(expectedHubGen = 41L)
        timed { gwEntered.await() }
        h2.applyAuthoritativeRosterLocked(listOf(m1A))
        h2.applyAuthoritativeRosterLocked(listOf(m1A.copy(manager = "manager-b")))
        releaseGw.complete(Unit)
        timed { h2.coordinator.awaitActiveJobsForTest() }
        assertEquals(
            "Unverified pre-hydration m1 quota must NOT attach to reassigned m1/B; hub-wide answer preserved",
            listOf<String?>(null),
            h2.state.value.machineManagement.gatewayQuotas.gateways.map { it.machine },
        )
        assertFalse(h2.state.value.machineManagement.gatewayQuotas.loaded)

        // 3) Round 11 P2-2: Offline computer with cached Herdr(known=false) + empty launchers invalidates caches on
        // offline->online transition so forceRefresh=false automatic reload fetches live online Herdr & launchers!
        val mOff = testMachine("mOff", name = "Sleepy Mac", online = false, manager = "manager-a")
        val h3 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(mOff),
                machineManagement = SpatialMachineManagementState(hubGeneration = 42L),
            ),
        )
        h3.wire.herdrHandler = { HerdrState(autostart = true, running = false, known = false) }
        h3.wire.launchersHandler = { emptyList() }
        h3.coordinator.loadMachineRuntime("mOff", forceRefresh = false, expectedHubGen = 42L, expectedManagerOwner = "manager-a")
        timed { h3.coordinator.awaitActiveJobsForTest() }
        assertEquals(false, h3.state.value.machineManagement.forMachine("mOff").herdr?.known)
        assertTrue(h3.state.value.machineManagement.forMachine("mOff").launchersLoaded)
        // Transition online -> caches invalidated -> automatic forceRefresh=false reload hits wire!
        h3.wire.herdrHandler = { HerdrState(autostart = true, running = true, known = true) }
        h3.wire.launchersHandler = { listOf(AgentLauncher(name = "claude", displayName = "Claude")) }
        h3.applyAuthoritativeRosterLocked(listOf(mOff.copy(online = true)))
        assertNull(h3.state.value.machineManagement.forMachine("mOff").herdr)
        assertFalse(h3.state.value.machineManagement.forMachine("mOff").launchersLoaded)
        h3.coordinator.loadMachineRuntime("mOff", forceRefresh = false, expectedHubGen = 42L, expectedManagerOwner = "manager-a")
        timed { h3.coordinator.awaitActiveJobsForTest() }
        assertEquals(true, h3.state.value.machineManagement.forMachine("mOff").herdr?.running)
        assertEquals(listOf("claude"), h3.state.value.machineManagement.forMachine("mOff").launchers.map { it.name })

        // 4) Round 11 P2-5: Deployment cycle (deploying=true -> false) observed BEFORE a queued deploy POST dispatches
        // MUST NOT falsely complete the newly dispatched deploy!
        val paused = StandardTestDispatcher()
        val mQ = testMachine("mQ", name = "Queued Deploy Box", online = true, deploying = false, manager = "manager-a")
        val h4 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(mQ),
                machineManagement = SpatialMachineManagementState(hubGeneration = 43L),
            ),
            ioDispatcher = paused,
        )
        h4.wire.deployHandler = {}
        h4.coordinator.deployMachine("mQ", expectedHubGen = 43L, expectedManagerOwner = "manager-a")
        // Prior separate deploy runs full cycle BEFORE our queued POST dispatches!
        h4.applyAuthoritativeRosterLocked(listOf(mQ.copy(deploying = true, deployPhase = "transferring")))
        h4.applyAuthoritativeRosterLocked(listOf(mQ.copy(deploying = false, deployPhase = null, deployError = null)))
        paused.scheduler.advanceUntilIdle()
        assertEquals(listOf("mQ"), h4.wire.deployCalls.toList())
        assertEquals(
            "Pre-dispatch unrelated deploy cycle must NOT falsely emit DeployCompleted for newly dispatched deploy",
            SpatialMachineNoticeKind.DeployStarted,
            h4.state.value.machineManagement.forMachine("mQ").feedback?.noticeKind,
        )
        assertEquals(0, h4.coordinator.trackedBookkeepingSizeForTest())

        // 5) Round 11 P2-8: Per-launcher quota served by fallback responding computer m2 is invalidated when m2 is removed or reassigned!
        val mReq = testMachine("m1", name = "Primary", online = true, manager = "manager-a")
        val mFallback = testMachine("m2", name = "Fallback", online = true, manager = "manager-a")
        val h5 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(mReq, mFallback),
                machineManagement = SpatialMachineManagementState(hubGeneration = 44L),
            ),
        )
        h5.wire.launchersHandler = { listOf(AgentLauncher(name = "claude")) }
        h5.wire.launcherQuotaHandler = { _, _, _ ->
            LauncherQuotaAnswer(machine = "m2", quota = LauncherQuota(gateway = "gw-fallback-m2"))
        }
        h5.coordinator.loadLaunchers("m1", forceRefresh = true, expectedHubGen = 44L, expectedManagerOwner = "manager-a")
        timed { h5.coordinator.awaitActiveJobsForTest() }
        h5.coordinator.loadLauncherQuota("m1", "claude", forceRefresh = true, expectedHubGen = 44L, expectedManagerOwner = "manager-a")
        timed { h5.coordinator.awaitActiveJobsForTest() }
        assertEquals("m2", h5.state.value.machineManagement.forMachine("m1").quotaByLauncher["claude"]?.responderMachineId)
        // Reassign fallback m2 to manager-b while keeping m1 unchanged -> m1's fallback quota must be pruned!
        h5.applyAuthoritativeRosterLocked(listOf(mReq, mFallback.copy(manager = "manager-b")))
        assertTrue(
            "Fallback quota attributed to m2 must be pruned when m2 is reassigned",
            h5.state.value.machineManagement.forMachine("m1").quotaByLauncher.isEmpty(),
        )

        // 6) Round 11 P2-3 & P2-4 & P2-7: Atomic MachinesEvent reconciliation + mid-flight revocation of parity & telemetry history!
        val controller = SpatialAppController()
        val emissions = CopyOnWriteArrayList<SpatialUiState>()
        val collectJob = kotlinx.coroutines.CoroutineScope(Dispatchers.Unconfined).launch {
            controller.state.collect { emissions += it }
        }
        val liveConn = persona.core.hub.OkHttpHubConnection(
            config = persona.core.hub.HubConnectionConfig(
                hubId = "hub-1",
                fingerprint = null,
                token = "tok",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = persona.core.hub.HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        try {
            controller.mutateStateForTest {
                it.copy(
                    workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                    machines = listOf(m1A),
                    hubParity = it.hubParity.copy(loading = true),
                    machineManagement = it.machineManagement.copy(
                        byMachine = mapOf(
                            "m1" to persona.spacepro.state.SpatialMachineDetailManagementState(
                                restartRequired = true,
                                observedManagerOwner = "manager-a",
                                ownerTracked = true,
                            ),
                        ),
                    ),
                )
            }
            emissions.clear()
            // Atomic MachinesEvent reassigning m1 to manager-b MUST NEVER emit an intermediate state with m1/B + A's restartRequired!
            controller.applyServerEventForTest(MachinesEvent(listOf(m1A.copy(manager = "manager-b"))))
            assertTrue(emissions.isNotEmpty())
            for (snap in emissions) {
                val m = snap.machines.firstOrNull { it.id == "m1" }
                if (m?.manager == "manager-b") {
                    assertFalse(
                        "Intermediate StateFlow emission must never pair m1/B with A's restartRequired",
                        snap.machineManagement.forMachine("m1").restartRequired,
                    )
                }
            }

            // Active telemetry 6h history fetch AND real suspended parity refresh -> revoke mid-flight ->
            // await the ACTUAL coordinator jobs to completion and prove neither late result commits AND loading clears!
            val histEntered = CompletableDeferred<Unit>()
            val releaseHist = CompletableDeferred<Unit>()
            controller.machineMetricsApiOverrideForTest = object : persona.core.contracts.api.MachineMetricsApi {
                override suspend fun dashboard(): persona.core.contracts.MetricsDashboard =
                    persona.core.contracts.MetricsDashboard(machines = emptyList())
                override suspend fun history(
                    machineId: String,
                    range: persona.core.contracts.MetricRange,
                ): persona.core.contracts.MetricsHistory {
                    histEntered.complete(Unit)
                    withContext(NonCancellable) {
                        timed { releaseHist.await() }
                    }
                    return persona.core.contracts.MetricsHistory(
                        metrics = persona.core.contracts.MachineMetrics(
                            machineId = machineId,
                            points = listOf(persona.core.contracts.MetricPoint(t = 1_700_000_000L, cpu = 42.0, mem = 55.0)),
                        ),
                    )
                }
            }
            val parityEntered = CompletableDeferred<Unit>()
            val releaseParity = CompletableDeferred<Unit>()
            val parityCoord = controller.parityCoordinatorForTest()
            parityCoord.liveManagersProbeOverrideForTest = {
                persona.spacepro.state.SpatialParityCoordinator.LiveManagersProbeOutcome(
                    confirmed = true,
                    defaultManagerOnline = true,
                    defaultManagerId = "manager-b",
                    liveManagerIds = setOf("manager-b"),
                    onlineSinceById = mapOf("manager-b" to "2026-12-23T00:00:00Z"),
                )
            }
            parityCoord.extensionsListingOverrideForTest = {
                parityEntered.complete(Unit)
                withContext(NonCancellable) {
                    timed { releaseParity.await() }
                }
                persona.core.contracts.api.ExtensionListing(
                    extensions = listOf(
                        persona.core.contracts.api.HubExtension(
                            id = "revoked-late-ext",
                            name = "Revoked Late Extension",
                            manager = "manager-b",
                            enabled = true,
                        ),
                    ),
                )
            }
            synchronized(controller.runtimeForTest().hubStorageLock) {
                controller.runtimeForTest().activeLiveConnection = liveConn
            }
            controller.mutateStateForTest {
                it.copy(hubParity = it.hubParity.copy(loading = false, extensions = emptyList()))
            }
            val liveGen = controller.state.value.machineManagement.hubGeneration
            controller.refreshHubParity(automatic = false, expectedHubGen = liveGen)
            timed { parityEntered.await() }
            val parityJob = controller.activeParitySyncJobForTest()
            assertNotNull("Expected active parity sync job while suspended", parityJob)
            assertTrue(controller.state.value.hubParity.loading)

            controller.loadMachineMetricsHistory("m1", persona.core.contracts.MetricRange.SixHours, expectedHubGen = liveGen)
            timed { histEntered.await() }
            val histJob = controller.activeMachineHistoryJobForTest("m1")
            assertNotNull("Expected active telemetry history job while suspended", histJob)
            assertTrue(controller.state.value.machineTelemetry.historyByMachine["m1"]?.loading == true)

            // Revoke connection while both real parity sync and 6h history are actively suspended!
            synchronized(controller.runtimeForTest().hubStorageLock) {
                controller.connectionCoordinatorForTest().invalidateOnLiveRevocationLocked()
            }
            controller.mutateStateForTest {
                it.copy(workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Revoked))
            }
            assertFalse("Revocation must clear hubParity.loading", controller.state.value.hubParity.loading)
            assertFalse("Revocation must clear telemetry history loading", controller.state.value.machineTelemetry.historyByMachine["m1"]?.loading == true)

            releaseParity.complete(Unit)
            releaseHist.complete(Unit)
            timed { parityJob!!.join() }
            timed { histJob!!.join() }
            assertFalse("Revoked parity job must keep loading=false", controller.state.value.hubParity.loading)
            assertTrue(
                "Revoked parity completion must never commit late extensions",
                controller.state.value.hubParity.extensions.none { it.id == "revoked-late-ext" },
            )
            assertFalse(
                "Revoked telemetry history job must keep loading=false",
                controller.state.value.machineTelemetry.historyByMachine["m1"]?.loading == true,
            )
            assertTrue(
                "Revoked telemetry completion must never commit points",
                controller.state.value.machineTelemetry.historyByMachine["m1"]?.points.orEmpty().isEmpty(),
            )
        } finally {
            collectJob.cancel()
            controller.machineMetricsApiOverrideForTest = null
            controller.parityCoordinatorForTest().liveManagersProbeOverrideForTest = null
            controller.parityCoordinatorForTest().extensionsListingOverrideForTest = null
            synchronized(controller.runtimeForTest().hubStorageLock) {
                controller.runtimeForTest().activeLiveConnection = null
            }
            liveConn.close()
        }
    }

    @Test
    fun round12Hardening_socketRemovalAuthorityFallbackQuotaAbaTelemetryOwnerRapidReloadDeployTimeoutReconnectAndCancelToken() = runBlocking {
        // 1) Round 12 P1-1: Destructive removal is bound to authenticated Online socket generation and fresh post-reconnect roster!
        val m1A = testMachine("m1", name = "Node Alpha", online = true, manager = "manager-a")
        val h1 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                hubFeatures = setOf("machine_remove"),
                machines = listOf(m1A),
                machineManagement = SpatialMachineManagementState(hubGeneration = 50L),
            ),
        )
        assertTrue(h1.state.value.machineManagement.liveRemovalAuthorized)
        h1.coordinator.openRemoveConfirm("m1", expectedHubGen = 50L, expectedManagerOwner = "manager-a")
        val promptA = h1.state.value.machineManagement.removePrompt
        assertNotNull(promptA)
        assertEquals(1L, promptA!!.socketGeneration)

        // Lose connectivity (Connecting + dropped socket hello): prompt must be cleared immediately and confirm rejected!
        h1.liveConnState = ConnectionState.Connecting
        h1.liveSocketGen = null
        synchronized(h1.lock) {
            val trans = h1.coordinator.prepareConnectionStateTransitionLocked(50L, null, ConnectionState.Connecting)
            h1.state.value = h1.state.value.copy(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Connecting),
                machineManagement = h1.coordinator.applyConnectionStateTransition(h1.state.value.machineManagement, trans),
            )
            h1.coordinator.onSocketHelloChangedLocked(50L, null, null)
        }
        assertNull("Disconnect must invalidate open remove confirmation", h1.state.value.machineManagement.removePrompt)
        assertFalse(h1.state.value.machineManagement.liveRemovalAuthorized)
        h1.coordinator.openRemoveConfirm("m1", expectedHubGen = 50L, expectedManagerOwner = "manager-a")
        assertNull("Disconnected live hub must not open remove confirm", h1.state.value.machineManagement.removePrompt)
        h1.coordinator.confirmRemove("m1", promptA.confirmToken, expectedHubGen = 50L)
        timed { h1.coordinator.awaitActiveJobsForTest() }
        assertTrue("Disconnected confirm must never dispatch DELETE", h1.wire.removeCalls.isEmpty())

        // Reconnect with replacement socket generation 2 and Online BEFORE fresh roster arrives -> removal STILL blocked!
        h1.liveSocketGen = 2L
        h1.liveConnState = ConnectionState.Online
        synchronized(h1.lock) {
            h1.coordinator.onSocketReconnectedLocked(50L, null, 2L)
            h1.coordinator.markSocketReadyLocked(50L, null, 2L)
            val trans = h1.coordinator.prepareConnectionStateTransitionLocked(50L, null, ConnectionState.Online)
            h1.state.value = h1.state.value.copy(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machineManagement = h1.coordinator.applyConnectionStateTransition(h1.state.value.machineManagement, trans),
            )
        }
        assertFalse("Before fresh post-reconnect roster, removal must remain unauthorized", h1.state.value.machineManagement.liveRemovalAuthorized)
        h1.coordinator.openRemoveConfirm("m1", expectedHubGen = 50L, expectedManagerOwner = "manager-a")
        assertNull("Cannot open remove confirm before post-reconnect roster arrives", h1.state.value.machineManagement.removePrompt)

        // Fresh roster arrives on socket gen 2 showing replacement m1/B -> removal unlocks ONLY for m1/B on gen 2!
        val m1B = testMachine("m1", name = "Node Alpha", online = true, manager = "manager-b")
        h1.applyAuthoritativeRosterLocked(listOf(m1B), sourceSocketGen = 2L)
        assertTrue(h1.state.value.machineManagement.liveRemovalAuthorized)
        h1.coordinator.openRemoveConfirm("m1", expectedHubGen = 50L, expectedManagerOwner = "manager-a")
        assertNull("Stale manager-a owner cannot open confirm for m1/B", h1.state.value.machineManagement.removePrompt)
        h1.coordinator.openRemoveConfirm("m1", expectedHubGen = 50L, expectedManagerOwner = "manager-b")
        val promptB = h1.state.value.machineManagement.removePrompt
        assertNotNull(promptB)
        assertEquals(2L, promptB!!.socketGeneration)
        // Even if socket drops right before queued confirmRemove executes, pre-dispatch check blocks DELETE!
        val pausedDisp = StandardTestDispatcher()
        val h1Race = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                hubFeatures = setOf("machine_remove"),
                machines = listOf(m1A),
                machineManagement = SpatialMachineManagementState(hubGeneration = 51L),
            ),
            ioDispatcher = pausedDisp,
        )
        h1Race.coordinator.openRemoveConfirm("m1", expectedHubGen = 51L, expectedManagerOwner = "manager-a")
        val raceToken = h1Race.state.value.machineManagement.removePrompt!!.confirmToken
        h1Race.coordinator.confirmRemove("m1", raceToken, expectedHubGen = 51L)
        // Simulate route/socket drop BEFORE queued coroutine runs
        h1Race.liveConnState = ConnectionState.WaitingForNetwork
        h1Race.liveSocketGen = null
        pausedDisp.scheduler.advanceUntilIdle()
        assertTrue("Queued remove must not dispatch once socket/Online drops", h1Race.wire.removeCalls.isEmpty())
        assertEquals(0, h1Race.coordinator.trackedBookkeepingSizeForTest())

        // 2) Round 12 P2-1: In-flight fallback launcher quota rejects ABA removed-and-reappeared responder m2/A!
        val mReq = testMachine("m1", name = "Primary", online = true, manager = "manager-a")
        val mFallback = testMachine("m2", name = "Fallback", online = true, manager = "manager-a")
        val h2 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(mReq, mFallback),
                machineManagement = SpatialMachineManagementState(hubGeneration = 52L),
            ),
        )
        h2.wire.launchersHandler = { listOf(AgentLauncher(name = "claude")) }
        val quotaEntered = CompletableDeferred<Unit>()
        val releaseQuota = CompletableDeferred<Unit>()
        h2.wire.launcherQuotaHandler = { _, _, _ ->
            quotaEntered.complete(Unit)
            timed { releaseQuota.await() }
            LauncherQuotaAnswer(machine = "m2", quota = LauncherQuota(gateway = "gw-old-m2"))
        }
        h2.coordinator.loadLaunchers("m1", forceRefresh = true, expectedHubGen = 52L, expectedManagerOwner = "manager-a")
        timed { h2.coordinator.awaitActiveJobsForTest() }
        h2.coordinator.loadLauncherQuota("m1", "claude", forceRefresh = true, expectedHubGen = 52L, expectedManagerOwner = "manager-a")
        timed { quotaEntered.await() }
        // Remove m2, then reintroduce m2 under manager-a (ABA) while quota request is still in flight!
        h2.applyAuthoritativeRosterLocked(listOf(mReq))
        h2.applyAuthoritativeRosterLocked(listOf(mReq, mFallback))
        releaseQuota.complete(Unit)
        timed { h2.coordinator.awaitActiveJobsForTest() }
        assertNull(
            "ABA removed-and-reappeared fallback responder m2 must NOT commit stale quota",
            h2.state.value.machineManagement.forMachine("m1").quotaByLauncher["claude"]?.answer,
        )
        assertFalse(h2.state.value.machineManagement.forMachine("m1").quotaByLauncher["claude"]?.loading == true)
        assertEquals(0, h2.coordinator.trackedBookkeepingSizeForTest())

        // 3) Round 12 P2-2: Telemetry history & cached dashboard metrics/loads cannot cross machine ownership changes!
        val ctrlTel = SpatialAppController()
        val telEntered = CompletableDeferred<Unit>()
        val releaseTel = CompletableDeferred<Unit>()
        ctrlTel.machineMetricsApiOverrideForTest = object : persona.core.contracts.api.MachineMetricsApi {
            override suspend fun dashboard(): persona.core.contracts.MetricsDashboard =
                persona.core.contracts.MetricsDashboard(machines = emptyList())
            override suspend fun history(
                machineId: String,
                range: persona.core.contracts.MetricRange,
            ): persona.core.contracts.MetricsHistory {
                telEntered.complete(Unit)
                withContext(NonCancellable) {
                    timed { releaseTel.await() }
                }
                return persona.core.contracts.MetricsHistory(
                    metrics = persona.core.contracts.MachineMetrics(
                        machineId = machineId,
                        latest = persona.core.contracts.MetricSample(t = 1_700_000_060L, cpu = 88.0),
                        points = listOf(persona.core.contracts.MetricPoint(t = 1_700_000_060L, cpu = 88.0, mem = 70.0)),
                    ),
                )
            }
        }
        val telEmissions = CopyOnWriteArrayList<SpatialUiState>()
        val telCollectJob = kotlinx.coroutines.CoroutineScope(Dispatchers.Unconfined).launch {
            ctrlTel.state.collect { telEmissions += it }
        }
        try {
            ctrlTel.mutateStateForTest {
                it.copy(
                    workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                    machines = listOf(m1A),
                    hubParity = it.hubParity.copy(
                        machineLoads = mapOf("m1" to persona.core.contracts.MetricSample(t = 1_700_000_000L, cpu = 65.0)),
                        machineMetrics = mapOf(
                            "m1" to persona.core.contracts.MachineMetrics(
                                machineId = "m1",
                                latest = persona.core.contracts.MetricSample(t = 1_700_000_000L, cpu = 65.0),
                            ),
                        ),
                    ),
                )
            }
            val telGen = ctrlTel.state.value.machineTelemetry.hubGeneration
            ctrlTel.loadMachineMetricsHistory("m1", persona.core.contracts.MetricRange.SixHours, expectedHubGen = telGen)
            timed { telEntered.await() }
            val telJob = ctrlTel.activeMachineHistoryJobForTest("m1")!!
            telEmissions.clear()
            // Reassign m1 to manager-b -> cached loads/metrics/history MUST clear atomically AND suspended 6h request must reject!
            ctrlTel.applyServerEventForTest(MachinesEvent(listOf(m1B)))
            for (snap in telEmissions) {
                if (snap.machines.firstOrNull { it.id == "m1" }?.manager == "manager-b") {
                    assertNull("Atomic transition must not expose manager-a load on manager-b", snap.hubParity.machineLoads["m1"])
                    assertNull("Atomic transition must not expose manager-a metrics on manager-b", snap.hubParity.machineMetrics["m1"])
                    assertNull("Atomic transition must not expose manager-a history on manager-b", snap.machineTelemetry.historyByMachine["m1"])
                }
            }
            releaseTel.complete(Unit)
            timed { telJob.join() }
            assertNull("Suspended manager-a history must not commit onto manager-b", ctrlTel.state.value.machineTelemetry.historyByMachine["m1"])
            assertNull("Suspended manager-a history must not populate manager-b loads", ctrlTel.state.value.hubParity.machineLoads["m1"])
            assertNull("Suspended manager-a history must not populate manager-b metrics", ctrlTel.state.value.hubParity.machineMetrics["m1"])
        } finally {
            telCollectJob.cancel()
            ctrlTel.machineMetricsApiOverrideForTest = null
        }

        // 4) Round 12 P2-3: Rapid offline->online transition bumps monotonic runtimeReloadGen even if Compose conflates online=true!
        val h3 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
                machineManagement = SpatialMachineManagementState(hubGeneration = 53L),
            ),
        )
        h3.wire.launchersHandler = { listOf(AgentLauncher(name = "claude")) }
        h3.coordinator.loadMachineRuntime("m1", forceRefresh = true, expectedHubGen = 53L, expectedManagerOwner = "manager-a")
        timed { h3.coordinator.awaitActiveJobsForTest() }
        val genBeforeFlip = h3.state.value.machineManagement.forMachine("m1").runtimeReloadGen
        assertTrue(h3.state.value.machineManagement.forMachine("m1").launchersLoaded)
        h3.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = false)))
        h3.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = true)))
        val afterFlip = h3.state.value.machineManagement.forMachine("m1")
        assertFalse(afterFlip.launchersLoaded)
        assertEquals(genBeforeFlip + 1L, afterFlip.runtimeReloadGen)

        // 5) Round 12 P2-4: Ambiguous deploy timeout reconciles cleanly when hub starts and completes deployment!
        val h4 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
                machineManagement = SpatialMachineManagementState(hubGeneration = 54L),
            ),
        )
        h4.wire.deployHandler = { throw HubFailure(HubError.Timeout, detail = "read timed out") }
        h4.coordinator.deployMachine("m1", expectedHubGen = 54L, expectedManagerOwner = "manager-a")
        timed { h4.coordinator.awaitActiveJobsForTest() }
        assertEquals(SpatialMachineErrorKind.Offline, h4.state.value.machineManagement.forMachine("m1").feedback?.errorKind)
        assertTrue(h4.state.value.machineManagement.forMachine("m1").deployAmbiguousFailure)
        // Hub subsequently starts and finishes deployment -> contradictory Offline error upgrades to DeployStarted -> DeployCompleted!
        h4.applyAuthoritativeRosterLocked(listOf(m1A.copy(deploying = true, deployPhase = "transferring")))
        assertEquals(SpatialMachineNoticeKind.DeployStarted, h4.state.value.machineManagement.forMachine("m1").feedback?.noticeKind)
        assertFalse(h4.state.value.machineManagement.forMachine("m1").deployAmbiguousFailure)
        h4.applyAuthoritativeRosterLocked(listOf(m1A.copy(deploying = false, deployPhase = null, deployError = null)))
        assertEquals(SpatialMachineNoticeKind.DeployCompleted, h4.state.value.machineManagement.forMachine("m1").feedback?.noticeKind)

        // 6) Round 12 P2-5: Reconnecting an ALREADY-online computer must NOT claim Reconnected from pre-request online=true!
        val h5 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
                machineManagement = SpatialMachineManagementState(hubGeneration = 55L),
            ),
        )
        h5.coordinator.reconnectMachine("m1", expectedHubGen = 55L, expectedManagerOwner = "manager-a")
        timed { h5.coordinator.awaitActiveJobsForTest() }
        assertEquals(
            "Online computer reconnect ack before roster drop must report Reconnecting, not Reconnected",
            SpatialMachineNoticeKind.Reconnecting,
            h5.state.value.machineManagement.forMachine("m1").feedback?.noticeKind,
        )
        // Post-dispatch offline -> online cycle confirms recovery -> upgrades to Reconnected!
        h5.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = false)))
        assertEquals(SpatialMachineNoticeKind.Reconnecting, h5.state.value.machineManagement.forMachine("m1").feedback?.noticeKind)
        h5.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = true)))
        assertEquals(SpatialMachineNoticeKind.Reconnected, h5.state.value.machineManagement.forMachine("m1").feedback?.noticeKind)

        // 7) Round 12 P2-6: Stale removal-cancel callback carrying prompt A's token cannot dismiss replacement prompt B!
        val m2A = testMachine("m2", name = "Node Beta", online = true, manager = "manager-a")
        val h6 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                hubFeatures = setOf("machine_remove"),
                machines = listOf(m1A, m2A),
                machineManagement = SpatialMachineManagementState(hubGeneration = 56L),
            ),
        )
        h6.coordinator.openRemoveConfirm("m1", expectedHubGen = 56L, expectedManagerOwner = "manager-a")
        val tokenA = h6.state.value.machineManagement.removePrompt!!.confirmToken
        h6.coordinator.openRemoveConfirm("m2", expectedHubGen = 56L, expectedManagerOwner = "manager-a")
        val tokenB = h6.state.value.machineManagement.removePrompt!!.confirmToken
        assertNotEquals(tokenA, tokenB)
        h6.coordinator.closeRemoveConfirm(expectedConfirmToken = tokenA, expectedHubGen = 56L)
        assertEquals("Stale cancel token A must not dismiss prompt B", "m2", h6.state.value.machineManagement.removePrompt?.machineId)
        h6.coordinator.closeRemoveConfirm(expectedConfirmToken = tokenB, expectedHubGen = 56L)
        assertNull("Matching cancel token B must dismiss prompt B", h6.state.value.machineManagement.removePrompt)
        assertEquals(0, h6.coordinator.trackedBookkeepingSizeForTest())
    }

    @Test
    fun round13Hardening_provenanceInvalidationRetryDeployErrorPreDispatchReconnectTelemetryIsolationAndLazyParityCleanup() = runBlocking {
        val m1A = testMachine("m1", name = "Node Alpha", online = true, manager = "manager-a")
        val m1B = testMachine("m1", name = "Node Alpha", online = true, manager = "manager-b")
        val m2B = testMachine("m2", name = "Node Beta", online = true, manager = "manager-b")

        // 1) Round 13 P1-1: Unproven roster (delayed Socket 1 MachinesEvent before Socket 2 FIFO Hello OR HTTP snapshot without current gen)
        // MUST NEVER inherit Socket 2's fresh destructive authority!
        val h1 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                hubFeatures = setOf("machine_remove"),
                machines = listOf(m1B),
                machineManagement = SpatialMachineManagementState(hubGeneration = 60L),
            ),
        )
        assertTrue(h1.state.value.machineManagement.liveRemovalAuthorized)
        h1.coordinator.openRemoveConfirm("m1", expectedHubGen = 60L, expectedManagerOwner = "manager-b")
        assertNotNull(h1.state.value.machineManagement.removePrompt)
        // Simulate an event-stream roster update arriving before current-socket FIFO Hello (isFromEventStream = true, eventStreamHelloSocketGen == null)
        synchronized(h1.lock) {
            h1.state.value = h1.state.value.copy(machines = listOf(m1A))
            h1.coordinator.onMachinesUpdatedLocked(60L, listOf(m1A), sourceSocketGen = null, isFromEventStream = true)
        }
        assertFalse("Unproven pre-Hello event roster must revoke liveRemovalAuthorized", h1.state.value.machineManagement.liveRemovalAuthorized)
        assertNull("Unproven roster must clear open removePrompt", h1.state.value.machineManagement.removePrompt)
        h1.coordinator.openRemoveConfirm("m1", expectedHubGen = 60L, expectedManagerOwner = "manager-a")
        assertNull("Must not open remove confirm against unproven roster", h1.state.value.machineManagement.removePrompt)
        // Re-establish freshness on socket gen 1, then verify an HTTP snapshot with sourceSocketGen=null does NOT inherit eventStreamHelloSocketGen!
        synchronized(h1.lock) {
            h1.coordinator.onEventStreamHelloDeliveredLocked(60L, null, 1L)
            h1.coordinator.onMachinesUpdatedLocked(60L, listOf(m1B), sourceSocketGen = 1L, isFromEventStream = false)
        }
        assertTrue(h1.state.value.machineManagement.liveRemovalAuthorized)
        synchronized(h1.lock) {
            h1.coordinator.onMachinesUpdatedLocked(60L, listOf(m1A), sourceSocketGen = null, isFromEventStream = false)
        }
        assertFalse("HTTP snapshot with unknown socket gen must NOT inherit event-stream Hello provenance", h1.state.value.machineManagement.liveRemovalAuthorized)

        // 2) Round 13 P2-4: Retrying a failed deployment whose prior deployError is still on the machine still reconciles timeout -> DeployStarted -> DeployCompleted!
        val mFailedPrior = m1A.copy(deploying = false, deployError = "previous package timeout")
        val h2 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(mFailedPrior),
                machineManagement = SpatialMachineManagementState(hubGeneration = 61L),
            ),
        )
        h2.wire.deployHandler = { throw HubFailure(HubError.Timeout, detail = "read timed out") }
        h2.coordinator.deployMachine("m1", expectedHubGen = 61L, expectedManagerOwner = "manager-a")
        timed { h2.coordinator.awaitActiveJobsForTest() }
        assertTrue(
            "Timeout during retry of prior failed deploy must keep deployAmbiguousFailure=true",
            h2.state.value.machineManagement.forMachine("m1").deployAmbiguousFailure,
        )
        assertEquals(SpatialMachineErrorKind.Offline, h2.state.value.machineManagement.forMachine("m1").feedback?.errorKind)
        h2.applyAuthoritativeRosterLocked(listOf(mFailedPrior.copy(deploying = true, deployPhase = "transferring", deployError = null)))
        assertEquals(SpatialMachineNoticeKind.DeployStarted, h2.state.value.machineManagement.forMachine("m1").feedback?.noticeKind)
        h2.applyAuthoritativeRosterLocked(listOf(mFailedPrior.copy(deploying = false, deployPhase = null, deployError = null)))
        assertEquals(SpatialMachineNoticeKind.DeployCompleted, h2.state.value.machineManagement.forMachine("m1").feedback?.noticeKind)

        // 3) Round 13 P2-5: Pre-dispatch HTTP snapshot containing online=false CANNOT manufacture post-dispatch reconnect evidence!
        val ctrlRec = SpatialAppController()
        val recWire = FakeWire()
        val recEntered = CompletableDeferred<Unit>()
        val releaseRec = CompletableDeferred<Unit>()
        recWire.reconnectHandler = {
            recEntered.complete(Unit)
            timed { releaseRec.await() }
        }
        ctrlRec.machineManagementWireOverrideForTest = recWire
        ctrlRec.mutateStateForTest {
            it.copy(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
            )
        }
        val recHubGen = ctrlRec.state.value.machineManagement.hubGeneration
        val preReconnectRosterSeq = ctrlRec.currentMachinesRosterAuthoritySeqForTest()
        ctrlRec.reconnectMachine("m1", expectedHubGen = recHubGen, expectedManagerOwner = "manager-a")
        timed { recEntered.await() }
        // Deliver pre-dispatch HTTP snapshot carrying offline m1A -> MUST be rejected by roster authority fencing!
        ctrlRec.reconcileLiveSnapshotForTest(
            machines = listOf(m1A.copy(online = false)),
            startRosterAuthoritySeq = preReconnectRosterSeq,
        )
        assertTrue("Pre-dispatch offline snapshot must not overwrite post-dispatch roster", ctrlRec.state.value.machines.first { it.id == "m1" }.online)
        assertFalse("Pre-dispatch offline snapshot must not set reconnectObservedOffline", ctrlRec.state.value.machineManagement.forMachine("m1").reconnectObservedOffline)
        releaseRec.complete(Unit)
        ctrlRec.awaitMachineManagementJobsForTest()
        assertEquals(
            "Online computer reconnect must report Reconnecting (not Reconnected) when only pre-dispatch offline snapshot occurred",
            SpatialMachineNoticeKind.Reconnecting,
            ctrlRec.state.value.machineManagement.forMachine("m1").feedback?.noticeKind,
        )

        // 4) Round 13 P2-10: Going offline + deploying=true in the SAME roster update MUST STILL clear contradictory Reconnected!
        val h4 = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
                machineManagement = SpatialMachineManagementState(
                    hubGeneration = 64L,
                    byMachine = mapOf(
                        "m1" to persona.spacepro.state.SpatialMachineDetailManagementState(
                            observedManagerOwner = "manager-a",
                            ownerTracked = true,
                            observedOnline = true,
                            feedback = persona.spacepro.state.SpatialMachineFeedback(noticeKind = SpatialMachineNoticeKind.Reconnected),
                        ),
                    ),
                ),
            ),
        )
        h4.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = false, deploying = true, deployPhase = "transferring")))
        assertNull(
            "Offline computer must never retain contradictory Reconnected notice even when deploy starts in the same roster update",
            h4.state.value.machineManagement.forMachine("m1").feedback,
        )
        assertTrue(h4.state.value.machineManagement.forMachine("m1").deployObservedActive)

        // 5) Round 13 P2-2, P2-9, P2-11: Untracked live dashboard fails closed, removing m1A preserves m2B telemetry,
        // and superseding/cancelled lazy parity jobs leak ZERO activeDashboardOwnersByOrderSeq entries!
        val ctrlPar = SpatialAppController()
        val liveConn = persona.core.hub.OkHttpHubConnection(
            config = persona.core.hub.HubConnectionConfig(
                hubId = "hub-1",
                fingerprint = null,
                token = "tok",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = persona.core.hub.HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        try {
            ctrlPar.mutateStateForTest {
                it.copy(
                    workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                    machines = listOf(m1A, m2B),
                )
            }
            val parHubGen = ctrlPar.state.value.machineManagement.hubGeneration
            // P2-2: requireTrackedOwners=true MUST reject an untracked dashboardOrderSeq (e.g. after clearLocked)!
            val untrackedSeq = ctrlPar.startDashboardMetricsOrderSeqForTest()
            synchronized(ctrlPar.runtimeForTest().hubStorageLock) {
                ctrlPar.parityCoordinatorForTest().applyParityResultLocked(
                    hubGen = parHubGen,
                    dashboardOrderSeq = untrackedSeq,
                    fullMetrics = mapOf(
                        "m1" to persona.core.contracts.MachineMetrics(
                            machineId = "m1",
                            latest = persona.core.contracts.MetricSample(t = 1_700_000_000L, cpu = 77.0),
                        ),
                    ),
                    requireTrackedOwners = true,
                )
            }
            assertNull("Untracked production dashboard must fail closed", ctrlPar.state.value.hubParity.machineMetrics["m1"])

            // P2-9: Removing m1A drops m1A's telemetry while leaving unrelated m2B's telemetry intact!
            val seqBoth = ctrlPar.startDashboardMetricsOrderSeqForTest()
            ctrlPar.applyDashboardMetricsForTest(
                fullMetrics = mapOf(
                    "m1" to persona.core.contracts.MachineMetrics(
                        machineId = "m1",
                        latest = persona.core.contracts.MetricSample(t = 1_700_000_010L, cpu = 31.0),
                    ),
                    "m2" to persona.core.contracts.MachineMetrics(
                        machineId = "m2",
                        latest = persona.core.contracts.MetricSample(t = 1_700_000_010L, cpu = 52.0),
                    ),
                ),
                dashboardOrderSeq = seqBoth,
            )
            assertNotNull(ctrlPar.state.value.hubParity.machineMetrics["m1"])
            assertNotNull(ctrlPar.state.value.hubParity.machineMetrics["m2"])
            ctrlPar.applyServerEventForTest(MachinesEvent(listOf(m2B)))
            assertNull("Removed m1A telemetry must be pruned", ctrlPar.state.value.hubParity.machineMetrics["m1"])
            assertNotNull("Unrelated m2B telemetry must survive m1A removal", ctrlPar.state.value.hubParity.machineMetrics["m2"])

            // P2-11: Overlapping/cancelled lazy parity jobs clean up ALL activeDashboardOwnersByOrderSeq entries via invokeOnCompletion!
            val gate1 = CompletableDeferred<Unit>()
            val release1 = CompletableDeferred<Unit>()
            val parityCoord = ctrlPar.parityCoordinatorForTest()
            parityCoord.liveManagersProbeOverrideForTest = {
                persona.spacepro.state.SpatialParityCoordinator.LiveManagersProbeOutcome(
                    confirmed = true,
                    defaultManagerOnline = true,
                    defaultManagerId = "manager-b",
                    liveManagerIds = setOf("manager-b"),
                    onlineSinceById = mapOf("manager-b" to "2026-12-23T00:00:00Z"),
                )
            }
            parityCoord.extensionsListingOverrideForTest = {
                gate1.complete(Unit)
                timed { release1.await() }
                persona.core.contracts.api.ExtensionListing(extensions = emptyList())
            }
            synchronized(ctrlPar.runtimeForTest().hubStorageLock) {
                ctrlPar.runtimeForTest().activeLiveConnection = liveConn
            }
            ctrlPar.refreshHubParity(automatic = false, expectedHubGen = parHubGen)
            val job1 = ctrlPar.activeParitySyncJobForTest()!!
            // Supersede immediately (cancelling job1 potentially before or during body execution)
            ctrlPar.refreshHubParity(automatic = false, expectedHubGen = parHubGen)
            val job2 = ctrlPar.activeParitySyncJobForTest()!!
            ctrlPar.refreshHubParity(automatic = false, expectedHubGen = parHubGen)
            val job3 = ctrlPar.activeParitySyncJobForTest()!!
            release1.complete(Unit)
            timed { job1.join() }
            timed { job2.join() }
            timed { job3.join() }
            assertEquals(
                "Cancelled and completed lazy parity jobs must leak 0 dashboard owner snapshots",
                0,
                ctrlPar.activeDashboardOwnersCountForTest(),
            )
        } finally {
            ctrlPar.parityCoordinatorForTest().liveManagersProbeOverrideForTest = null
            ctrlPar.parityCoordinatorForTest().extensionsListingOverrideForTest = null
            synchronized(ctrlPar.runtimeForTest().hubStorageLock) {
                ctrlPar.runtimeForTest().activeLiveConnection = null
            }
            liveConn.close()
        }
    }

    @Test
    fun round14Hardening_dispatcherDisconnectedProvenanceUntrackedEmptyDashboardConcurrentReconnectDeployMultiManagerHttpCacheAndHerdrContradiction() = runBlocking {
        val m1A = testMachine("m1", name = "Node Alpha", online = true, manager = "manager-a")
        val m1B = testMachine("m1", name = "Node Alpha", online = true, manager = "manager-b")
        val m2B = testMachine("m2", name = "Node Beta", online = true, manager = "manager-b")

        // 1) Round 14 P1-1: Real SpatialServerEventDispatcher MUST drop delayed live MachinesEvent when currentHello is null (disconnected interval)!
        val ctrlDisp = SpatialAppController()
        val liveConn = persona.core.hub.OkHttpHubConnection(
            config = persona.core.hub.HubConnectionConfig(
                hubId = "hub-1",
                fingerprint = null,
                token = "tok",
                endpoints = emptyList(),
                version = "test",
            ),
            initialNetwork = persona.core.hub.HubNetwork(id = "test"),
            connectOnCreation = false,
        )
        try {
            ctrlDisp.mutateStateForTest {
                it.copy(
                    workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                    machines = listOf(m1B),
                )
            }
            synchronized(ctrlDisp.runtimeForTest().hubStorageLock) {
                ctrlDisp.runtimeForTest().activeLiveConnection = liveConn
            }
            assertNull("Disconnected OkHttpHubConnection has currentHello == null", liveConn.currentHello.value)
            val eventSeqBefore = ctrlDisp.currentMachinesEventSeqForTest()
            val rosterSeqBefore = ctrlDisp.currentMachinesRosterAuthoritySeqForTest()
            // Deliver delayed old-socket MachinesEvent(m1A) through REAL SpatialServerEventDispatcher!
            ctrlDisp.applyServerEventForTest(MachinesEvent(listOf(m1A)), liveConnectionOverride = liveConn)
            assertEquals("Disconnected delayed MachinesEvent must NOT overwrite fresher m1B", "manager-b", ctrlDisp.state.value.machines.first { it.id == "m1" }.manager)
            assertEquals("Disconnected delayed MachinesEvent must NOT advance machinesEventSeq", eventSeqBefore, ctrlDisp.currentMachinesEventSeqForTest())
            assertEquals("Disconnected delayed MachinesEvent must NOT advance machinesRosterAuthoritySeq", rosterSeqBefore, ctrlDisp.currentMachinesRosterAuthoritySeqForTest())
        } finally {
            synchronized(ctrlDisp.runtimeForTest().hubStorageLock) {
                ctrlDisp.runtimeForTest().activeLiveConnection = null
            }
            liveConn.close()
        }

        // 2) Round 14 P2-2: Empty untracked production dashboard AND untracked metricsUnsupported MUST NOT clear existing metrics/loads/history!
        val ctrlDash = SpatialAppController()
        ctrlDash.mutateStateForTest {
            it.copy(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
            )
        }
        val dashGen = ctrlDash.state.value.machineManagement.hubGeneration
        val seqSeed = ctrlDash.startDashboardMetricsOrderSeqForTest()
        ctrlDash.applyDashboardMetricsForTest(
            fullMetrics = mapOf(
                "m1" to persona.core.contracts.MachineMetrics(
                    machineId = "m1",
                    latest = persona.core.contracts.MetricSample(t = 1_700_000_010L, cpu = 44.0),
                ),
            ),
            dashboardOrderSeq = seqSeed,
        )
        assertNotNull(ctrlDash.state.value.hubParity.machineMetrics["m1"])
        assertNotNull(ctrlDash.state.value.hubParity.machineLoads["m1"])
        val untrackedEmptySeq = ctrlDash.startDashboardMetricsOrderSeqForTest()
        synchronized(ctrlDash.runtimeForTest().hubStorageLock) {
            ctrlDash.parityCoordinatorForTest().applyParityResultLocked(
                hubGen = dashGen,
                dashboardOrderSeq = untrackedEmptySeq,
                fullMetrics = emptyMap(),
                requireTrackedOwners = true,
            )
        }
        assertNotNull("Untracked empty production dashboard must NOT clear existing metrics", ctrlDash.state.value.hubParity.machineMetrics["m1"])
        assertNotNull("Untracked empty production dashboard must NOT clear existing loads", ctrlDash.state.value.hubParity.machineLoads["m1"])
        val untracked404Seq = ctrlDash.startDashboardMetricsOrderSeqForTest()
        synchronized(ctrlDash.runtimeForTest().hubStorageLock) {
            ctrlDash.parityCoordinatorForTest().applyParityResultLocked(
                hubGen = dashGen,
                dashboardOrderSeq = untracked404Seq,
                metricsUnsupported = true,
                requireTrackedOwners = true,
            )
        }
        assertFalse("Untracked metricsUnsupported must NOT mark telemetry unsupported", ctrlDash.state.value.machineTelemetry.metricsUnsupported)
        assertNotNull("Untracked metricsUnsupported must NOT wipe metrics", ctrlDash.state.value.hubParity.machineMetrics["m1"])

        // 3) Round 14 P2-4: Concurrent reconnect initiated while a deploy retry is suspended MUST NOT wipe deployBaselineError!
        val mRetryPriorErr = m1A.copy(deploying = false, deployError = "prior package error")
        val hDeployRec = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(mRetryPriorErr),
                machineManagement = SpatialMachineManagementState(hubGeneration = 70L),
            ),
        )
        val deployEntered = CompletableDeferred<Unit>()
        val releaseDeploy = CompletableDeferred<Unit>()
        hDeployRec.wire.deployHandler = {
            deployEntered.complete(Unit)
            timed { releaseDeploy.await() }
            throw HubFailure(HubError.Timeout, detail = "read timed out")
        }
        hDeployRec.coordinator.deployMachine("m1", expectedHubGen = 70L, expectedManagerOwner = "manager-a")
        timed { deployEntered.await() }
        // Start concurrent reconnect while deploy retry is suspended!
        hDeployRec.coordinator.reconnectMachine("m1", expectedHubGen = 70L, expectedManagerOwner = "manager-a")
        releaseDeploy.complete(Unit)
        timed { hDeployRec.coordinator.awaitActiveJobsForTest() }
        assertTrue(
            "Concurrent reconnect must preserve deployBaselineError so timed-out deploy retry keeps deployAmbiguousFailure=true",
            hDeployRec.state.value.machineManagement.forMachine("m1").deployAmbiguousFailure,
        )
        hDeployRec.applyAuthoritativeRosterLocked(listOf(mRetryPriorErr.copy(deploying = true, deployPhase = "transferring", deployError = null)))
        assertEquals(SpatialMachineNoticeKind.DeployStarted, hDeployRec.state.value.machineManagement.forMachine("m1").feedback?.noticeKind)
        hDeployRec.applyAuthoritativeRosterLocked(listOf(mRetryPriorErr.copy(deploying = false, deployPhase = null, deployError = null)))
        assertEquals(SpatialMachineNoticeKind.DeployCompleted, hDeployRec.state.value.machineManagement.forMachine("m1").feedback?.noticeKind)

        // 4) Round 14 P2-9: Real HttpMachineMetricsApi via fetchDashboardWithPartialTracking —
        // (a) manager-a 503 + manager-b 200 fresh reassigned m1B delivers fresh m1B (never shadowed by A's old cache!)
        // (b) removing m1A + manager-a 200([]) + manager-b 503 flags partialFailure=true so m2B telemetry is preserved!
        val ctrlHttp = SpatialAppController()
        ctrlHttp.mutateStateForTest {
            it.copy(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A, m2B),
            )
        }
        val httpGen = ctrlHttp.state.value.machineManagement.hubGeneration
        var mgrAStatus = 200
        var mgrBStatus = 200
        var mgrABody = """{"machines":[{"machine_id":"m1","online":true,"latest":{"t":1700000010,"cpu":11.0},"points":[]}]}"""
        var mgrBBody = """{"machines":[{"machine_id":"m2","online":true,"latest":{"t":1700000010,"cpu":22.0},"points":[]}]}"""
        val fakeHttpClient = okhttp3.OkHttpClient.Builder()
            .addInterceptor { chain ->
                val req = chain.request()
                val path = req.url.encodedPath
                val mgr = req.url.queryParameter("manager")
                val (code, body) = when {
                    path.endsWith("/api/v1/managers") -> 200 to """{"managers":[{"id":"manager-a","online":true},{"id":"manager-b","online":true}]}"""
                    path.endsWith("/api/v1/metrics") && mgr == "manager-a" -> mgrAStatus to mgrABody
                    path.endsWith("/api/v1/metrics") && mgr == "manager-b" -> mgrBStatus to mgrBBody
                    else -> 404 to "{}"
                }
                okhttp3.Response.Builder()
                    .request(req)
                    .protocol(okhttp3.Protocol.HTTP_1_1)
                    .code(code)
                    .message(if (code == 200) "OK" else "Error")
                    .body(body.toResponseBody("application/json".toMediaType()))
                    .build()
            }
            .build()
        val parCoord = ctrlHttp.parityCoordinatorForTest()
        // Initial healthy fetch populates m1/A (cpu=11) and m2/B (cpu=22)
        val seq1 = ctrlHttp.startDashboardMetricsOrderSeqForTest()
        val out1 = parCoord.fetchDashboardWithPartialTracking(httpGen, "http://127.0.0.1:18499", "tok", fakeHttpClient, { true })
        assertFalse(out1.partialFailure)
        synchronized(ctrlHttp.runtimeForTest().hubStorageLock) {
            parCoord.applyParityResultLocked(httpGen, seq1, fullMetrics = out1.machines, freshlyDecodedIds = out1.freshlyDecodedIds, partialDashboardFailure = out1.partialFailure)
        }
        assertEquals(11.0, ctrlHttp.state.value.hubParity.machineMetrics["m1"]?.latest?.cpu)
        assertEquals(22.0, ctrlHttp.state.value.hubParity.machineMetrics["m2"]?.latest?.cpu)
        // Reassign m1 to manager-b; now manager-a returns 503 while manager-b returns fresh m1/B (cpu=93)!
        ctrlHttp.applyServerEventForTest(MachinesEvent(listOf(m1B, m2B)))
        assertNull("Reassignment must clear old manager-a telemetry", ctrlHttp.state.value.hubParity.machineMetrics["m1"])
        mgrAStatus = 503
        mgrABody = """{"error":"manager_offline"}"""
        mgrBBody = """{"machines":[{"machine_id":"m1","online":true,"latest":{"t":1700000050,"cpu":93.0},"points":[]},{"machine_id":"m2","online":true,"latest":{"t":1700000050,"cpu":25.0},"points":[]}]}"""
        val seq2 = ctrlHttp.startDashboardMetricsOrderSeqForTest()
        val out2 = parCoord.fetchDashboardWithPartialTracking(httpGen, "http://127.0.0.1:18499", "tok", fakeHttpClient, { true })
        assertTrue("Manager A 503 must be flagged as partialFailure", out2.partialFailure)
        assertEquals("Manager B fresh m1/B must NOT be shadowed by stale Manager A cache", 93.0, out2.machines["m1"]?.latest?.cpu)
        synchronized(ctrlHttp.runtimeForTest().hubStorageLock) {
            parCoord.applyParityResultLocked(httpGen, seq2, fullMetrics = out2.machines, freshlyDecodedIds = out2.freshlyDecodedIds, partialDashboardFailure = out2.partialFailure)
        }
        assertEquals(93.0, ctrlHttp.state.value.hubParity.machineMetrics["m1"]?.latest?.cpu)
        // Now remove m1; manager-a returns 200([]) while manager-b returns 503 -> partialFailure=true MUST preserve m2/B telemetry!
        ctrlHttp.applyServerEventForTest(MachinesEvent(listOf(m2B)))
        mgrAStatus = 200
        mgrABody = """{"machines":[]}"""
        mgrBStatus = 503
        mgrBBody = """{"error":"manager_offline"}"""
        val seq3 = ctrlHttp.startDashboardMetricsOrderSeqForTest()
        val out3 = parCoord.fetchDashboardWithPartialTracking(httpGen, "http://127.0.0.1:18499", "tok", fakeHttpClient, { true })
        assertTrue(out3.partialFailure)
        synchronized(ctrlHttp.runtimeForTest().hubStorageLock) {
            parCoord.applyParityResultLocked(httpGen, seq3, fullMetrics = out3.machines, freshlyDecodedIds = out3.freshlyDecodedIds, partialDashboardFailure = out3.partialFailure)
        }
        assertEquals("Partial 503 dashboard from manager-b must preserve existing m2/B telemetry", 25.0, ctrlHttp.state.value.hubParity.machineMetrics["m2"]?.latest?.cpu)

        // 5) Round 14 P2-10: Contradicting unrelated HerdrStarted on offline roster MUST NOT erase concurrent reconnect evidence!
        val hHerdrRec = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
                machineManagement = SpatialMachineManagementState(hubGeneration = 71L),
            ),
        )
        val recGate = CompletableDeferred<Unit>()
        val releaseRecGate = CompletableDeferred<Unit>()
        hHerdrRec.wire.reconnectHandler = {
            recGate.complete(Unit)
            timed { releaseRecGate.await() }
        }
        hHerdrRec.coordinator.reconnectMachine("m1", expectedHubGen = 71L, expectedManagerOwner = "manager-a")
        timed { recGate.await() }
        // Start Herdr concurrently while reconnect is in flight -> wait reactively for HerdrStarted!
        hHerdrRec.coordinator.startHerdr("m1", expectedHubGen = 71L, expectedManagerOwner = "manager-a")
        timed {
            hHerdrRec.state.first {
                it.machineManagement.forMachine("m1").feedback?.noticeKind == SpatialMachineNoticeKind.HerdrStarted
            }
        }
        // Offline roster update simultaneously contradicts HerdrStarted AND supplies reconnectObservedOffline=true!
        hHerdrRec.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = false)))
        assertNull("Offline roster must clear contradicted HerdrStarted notice", hHerdrRec.state.value.machineManagement.forMachine("m1").feedback)
        assertTrue(
            "Contradicted HerdrStarted cleanup must preserve independent reconnectObservedOffline evidence",
            hHerdrRec.state.value.machineManagement.forMachine("m1").reconnectObservedOffline,
        )
        // Subsequent online roster + reconnect ack MUST publish Reconnected (not stay stuck on Reconnecting)!
        hHerdrRec.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = true)))
        releaseRecGate.complete(Unit)
        timed { hHerdrRec.coordinator.awaitActiveJobsForTest() }
        assertEquals(SpatialMachineNoticeKind.Reconnected, hHerdrRec.state.value.machineManagement.forMachine("m1").feedback?.noticeKind)
        assertEquals(0, hHerdrRec.coordinator.trackedBookkeepingSizeForTest())
    }

    @Test
    fun round15And16Hardening_feedbackTokenArbitrationBothCompletionOrdersAndStructuralHttp200Validation() = runBlocking {
        val m1A = testMachine("m1", name = "Node Alpha", online = true, manager = "manager-a")
        val m2B = testMachine("m2", name = "Node Beta", online = true, manager = "manager-b")

        // 1) Round 15/16 P2-1 & P2-2 Order A: Deploy suspended -> Reconnect publishes Reconnecting ->
        //    Deploy times out (error wins arbitration) -> stale dismiss callback with Reconnecting token is REJECTED ->
        //    offline->online records Reconnected without erasing Deploy error -> dismissing Deploy error reveals Reconnected!
        val mRetryErr = m1A.copy(deploying = false, deployError = "prior timeout")
        val hOrderA = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(mRetryErr),
                machineManagement = SpatialMachineManagementState(hubGeneration = 80L),
            ),
        )
        val deployGate = CompletableDeferred<Unit>()
        val releaseDeploy = CompletableDeferred<Unit>()
        hOrderA.wire.deployHandler = {
            deployGate.complete(Unit)
            timed { releaseDeploy.await() }
            throw HubFailure(HubError.Timeout, detail = "read timed out")
        }
        hOrderA.coordinator.deployMachine("m1", expectedHubGen = 80L, expectedManagerOwner = "manager-a")
        timed { deployGate.await() }
        // Reconnect completes FIRST while deploy is still suspended -> Reconnecting is rendered with token T_rec!
        hOrderA.coordinator.reconnectMachine("m1", expectedHubGen = 80L, expectedManagerOwner = "manager-a")
        timed {
            hOrderA.state.first {
                it.machineManagement.forMachine("m1").feedback?.noticeKind == SpatialMachineNoticeKind.Reconnecting
            }
        }
        val staleRecToken = hOrderA.state.value.machineManagement.forMachine("m1").feedback!!.token
        assertTrue(staleRecToken > 0L)
        // Now deploy times out -> Deploy error wins arbitration over non-error Reconnecting while keeping Reconnecting in feedbackByOwner!
        releaseDeploy.complete(Unit)
        timed { hOrderA.coordinator.awaitActiveJobsForTest() }
        val deployErrFb = hOrderA.state.value.machineManagement.forMachine("m1").feedback
        assertEquals(SpatialMachineErrorKind.Offline, deployErrFb?.errorKind)
        assertEquals(persona.spacepro.state.SpatialMachineFeedbackOwner.Deploy, deployErrFb?.owner)
        assertTrue(hOrderA.state.value.machineManagement.forMachine("m1").deployAmbiguousFailure)
        assertEquals("prior timeout", hOrderA.state.value.machineManagement.forMachine("m1").deployBaselineError)

        // Stale Compose dismiss callback carrying rendered Reconnecting token MUST be rejected!
        hOrderA.coordinator.dismissMachineFeedback("m1", expectedFeedbackToken = staleRecToken, expectedHubGen = 80L)
        assertEquals(deployErrFb?.token, hOrderA.state.value.machineManagement.forMachine("m1").feedback?.token)
        assertTrue("Stale dismiss must preserve deployAmbiguousFailure", hOrderA.state.value.machineManagement.forMachine("m1").deployAmbiguousFailure)
        assertEquals("prior timeout", hOrderA.state.value.machineManagement.forMachine("m1").deployBaselineError)

        // Subsequent offline->online cycle upgrades Reconnect slot to Reconnected WITHOUT erasing unseen Deploy error!
        hOrderA.applyAuthoritativeRosterLocked(listOf(mRetryErr.copy(online = false)))
        hOrderA.applyAuthoritativeRosterLocked(listOf(mRetryErr.copy(online = true)))
        assertEquals(
            "Unseen Deploy error must outrank Reconnected until user dismisses or deploy resolves",
            SpatialMachineErrorKind.Offline,
            hOrderA.state.value.machineManagement.forMachine("m1").feedback?.errorKind,
        )
        assertEquals(
            SpatialMachineNoticeKind.Reconnected,
            hOrderA.state.value.machineManagement.forMachine("m1").feedbackByOwner[persona.spacepro.state.SpatialMachineFeedbackOwner.Reconnect]?.noticeKind,
        )
        // Dismissing Deploy error with its exact token clears Deploy tracking AND immediately surfaces Reconnected underneath!
        hOrderA.coordinator.dismissMachineFeedback("m1", expectedFeedbackToken = deployErrFb!!.token, expectedHubGen = 80L)
        assertFalse(hOrderA.state.value.machineManagement.forMachine("m1").deployAmbiguousFailure)
        assertNull(hOrderA.state.value.machineManagement.forMachine("m1").deployBaselineError)
        assertEquals(
            "Dismissing Deploy error must reveal preserved Reconnected notice",
            SpatialMachineNoticeKind.Reconnected,
            hOrderA.state.value.machineManagement.forMachine("m1").feedback?.noticeKind,
        )

        // 2) Round 15/16 P2-1 direct Reconnect dismissal + P2-2 Order B:
        //    Deploy times out FIRST -> Reconnect finishes SECOND (Deploy error stays visible, Reconnecting preserved) ->
        //    new hub deployError resolves Deploy slot -> Reconnecting immediately surfaces -> offline->online -> Reconnected!
        val hOrderB = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A),
                machineManagement = SpatialMachineManagementState(hubGeneration = 81L),
            ),
        )
        hOrderB.wire.deployHandler = { throw HubFailure(HubError.Timeout, detail = "read timed out") }
        hOrderB.coordinator.deployMachine("m1", expectedHubGen = 81L, expectedManagerOwner = "manager-a")
        timed { hOrderB.coordinator.awaitActiveJobsForTest() }
        assertTrue(hOrderB.state.value.machineManagement.forMachine("m1").deployAmbiguousFailure)
        hOrderB.coordinator.reconnectMachine("m1", expectedHubGen = 81L, expectedManagerOwner = "manager-a")
        timed { hOrderB.coordinator.awaitActiveJobsForTest() }
        // Deploy error wins arbitration while Reconnecting lives independently in feedbackByOwner!
        assertEquals(SpatialMachineErrorKind.Offline, hOrderB.state.value.machineManagement.forMachine("m1").feedback?.errorKind)
        assertEquals(
            SpatialMachineNoticeKind.Reconnecting,
            hOrderB.state.value.machineManagement.forMachine("m1").feedbackByOwner[persona.spacepro.state.SpatialMachineFeedbackOwner.Reconnect]?.noticeKind,
        )
        // Hub reports a new deployError -> Deploy slot clears, revealing independent Reconnecting!
        hOrderB.applyAuthoritativeRosterLocked(listOf(m1A.copy(deploying = false, deployError = "new deploy failed")))
        assertFalse(hOrderB.state.value.machineManagement.forMachine("m1").deployAmbiguousFailure)
        assertEquals(
            "Deploy failure cleanup must reveal independent Reconnecting feedback",
            SpatialMachineNoticeKind.Reconnecting,
            hOrderB.state.value.machineManagement.forMachine("m1").feedback?.noticeKind,
        )
        // Subsequent offline -> online cycle completes reconnect -> publishes Reconnected!
        hOrderB.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = false, deployError = "new deploy failed")))
        hOrderB.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = true, deployError = "new deploy failed")))
        assertEquals(SpatialMachineNoticeKind.Reconnected, hOrderB.state.value.machineManagement.forMachine("m1").feedback?.noticeKind)

        // Direct Reconnect dismissal while a separate deploy retry is suspended preserves deployBaselineError!
        val hDismissRec = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(mRetryErr),
                machineManagement = SpatialMachineManagementState(hubGeneration = 82L),
            ),
        )
        val deployGate2 = CompletableDeferred<Unit>()
        val releaseDeploy2 = CompletableDeferred<Unit>()
        hDismissRec.wire.deployHandler = {
            deployGate2.complete(Unit)
            timed { releaseDeploy2.await() }
            throw HubFailure(HubError.Timeout, detail = "read timed out")
        }
        hDismissRec.coordinator.deployMachine("m1", expectedHubGen = 82L, expectedManagerOwner = "manager-a")
        timed { deployGate2.await() }
        hDismissRec.coordinator.reconnectMachine("m1", expectedHubGen = 82L, expectedManagerOwner = "manager-a")
        timed {
            hDismissRec.state.first {
                it.machineManagement.forMachine("m1").feedback?.noticeKind == SpatialMachineNoticeKind.Reconnecting
            }
        }
        val activeRecToken = hDismissRec.state.value.machineManagement.forMachine("m1").feedback!!.token
        hDismissRec.coordinator.dismissMachineFeedback("m1", expectedFeedbackToken = activeRecToken, expectedHubGen = 82L)
        assertNull(hDismissRec.state.value.machineManagement.forMachine("m1").feedback)
        assertEquals("prior timeout", hDismissRec.state.value.machineManagement.forMachine("m1").deployBaselineError)
        releaseDeploy2.complete(Unit)
        timed { hDismissRec.coordinator.awaitActiveJobsForTest() }
        assertTrue(hDismissRec.state.value.machineManagement.forMachine("m1").deployAmbiguousFailure)
        // Global feedback dismissal also rejects stale tokens!
        val hGlobal = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Demo,
                machines = listOf(m1A, m2B),
                machineManagement = SpatialMachineManagementState(hubGeneration = 83L),
            ),
        )
        hGlobal.coordinator.openRemoveConfirm("m2", expectedHubGen = 83L, expectedManagerOwner = "manager-b")
        hGlobal.coordinator.confirmRemove("m2", hGlobal.state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = 83L)
        val globalTok = hGlobal.state.value.machineManagement.globalFeedback!!.token
        hGlobal.coordinator.dismissGlobalFeedback(expectedFeedbackToken = globalTok + 999L, expectedHubGen = 83L)
        assertNotNull("Stale global dismiss token must be ignored", hGlobal.state.value.machineManagement.globalFeedback)
        hGlobal.coordinator.dismissGlobalFeedback(expectedFeedbackToken = globalTok, expectedHubGen = 83L)
        assertNull("Matching global dismiss token must clear global feedback", hGlobal.state.value.machineManagement.globalFeedback)

        // 3) Round 15/16 P2-3: Truncated HTTP 200 stream, malformed JSON, AND structurally corrupted HTTP 200
        //    payloads (`{"machines":[{}]}`, `{}`, `{"machines":null}`, `{"machines":"bad"}`) ALL set partialFailure=true
        //    and preserve unrelated Manager B's telemetry, while legitimate `{"machines":[]}` and malformed optional
        //    sample fields remain structurally valid!
        val ctrlHttp = SpatialAppController()
        ctrlHttp.mutateStateForTest {
            it.copy(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                machines = listOf(m1A, m2B),
            )
        }
        val httpGen = ctrlHttp.state.value.machineManagement.hubGeneration
        var mgrBMode = "healthy"
        val fakeClient = okhttp3.OkHttpClient.Builder()
            .addInterceptor { chain ->
                val req = chain.request()
                val path = req.url.encodedPath
                val mgr = req.url.queryParameter("manager")
                val jsonMedia = "application/json".toMediaType()
                val body: okhttp3.ResponseBody = when {
                    path.endsWith("/api/v1/managers") ->
                        """{"managers":[{"id":"manager-a","online":true},{"id":"manager-b","online":true}]}""".toResponseBody(jsonMedia)
                    path.endsWith("/api/v1/metrics") && mgr == "manager-a" ->
                        """{"machines":[]}""".toResponseBody(jsonMedia)
                    path.endsWith("/api/v1/metrics") && mgr == "manager-b" -> when (mgrBMode) {
                        "healthy" -> """{"machines":[{"machine_id":"m2","online":true,"latest":{"t":1700000010,"cpu":41.0},"points":[]}]}""".toResponseBody(jsonMedia)
                        "bad_optional" -> """{"machines":[{"machine_id":"m2","online":true,"latest":"corrupted_optional_field","points":[]}]}""".toResponseBody(jsonMedia)
                        "corrupt_entry" -> """{"machines":[{}]}""".toResponseBody(jsonMedia)
                        "missing_field" -> """{"error":"proxy_200_error"}""".toResponseBody(jsonMedia)
                        "null_machines" -> """{"machines":null}""".toResponseBody(jsonMedia)
                        "malformed" -> """{"machines":[{"machine_id":"m2", NOT_JSON""".toResponseBody(jsonMedia)
                        "truncated" -> object : okhttp3.ResponseBody() {
                            override fun contentType() = jsonMedia
                            override fun contentLength() = -1L
                            override fun source(): okio.BufferedSource = okio.Buffer().apply {
                                writeUtf8("""{"machines":[""")
                            }.let {
                                object : okio.ForwardingSource(it) {
                                    override fun read(sink: okio.Buffer, byteCount: Long): Long {
                                        throw java.io.IOException("unexpected EOF mid-body")
                                    }
                                }.buffer()
                            }
                        }
                        else -> "{}".toResponseBody(jsonMedia)
                    }
                    else -> "{}".toResponseBody(jsonMedia)
                }
                okhttp3.Response.Builder()
                    .request(req)
                    .protocol(okhttp3.Protocol.HTTP_1_1)
                    .code(200)
                    .message("OK")
                    .body(body)
                    .build()
            }
            .build()
        val parCoord = ctrlHttp.parityCoordinatorForTest()
        assertTrue(parCoord.isDashboardMembershipStructurallyValid("""{"machines":[]}"""))
        assertTrue(parCoord.isDashboardMembershipStructurallyValid("""{"machines":[{"machine_id":"m2","latest":"bad_optional"}]}"""))
        assertFalse(parCoord.isDashboardMembershipStructurallyValid("""{"machines":[{}]}"""))
        assertFalse(parCoord.isDashboardMembershipStructurallyValid("""{}"""))
        assertFalse(parCoord.isDashboardMembershipStructurallyValid("""{"machines":null}"""))
        assertFalse(parCoord.isDashboardMembershipStructurallyValid("""{"machines":"bad"}"""))
        assertFalse(parCoord.isDashboardMembershipStructurallyValid("""{"machines":[{"machine_id":123}]}"""))

        // Seed healthy m2/B (cpu=41)
        val s1 = ctrlHttp.startDashboardMetricsOrderSeqForTest()
        val o1 = parCoord.fetchDashboardWithPartialTracking(httpGen, "http://127.0.0.1:18499", "tok", fakeClient, { true })
        assertFalse(o1.partialFailure)
        synchronized(ctrlHttp.runtimeForTest().hubStorageLock) {
            parCoord.applyParityResultLocked(httpGen, s1, fullMetrics = o1.machines, freshlyDecodedIds = o1.freshlyDecodedIds, partialDashboardFailure = o1.partialFailure)
        }
        assertEquals(41.0, ctrlHttp.state.value.hubParity.machineMetrics["m2"]?.latest?.cpu)

        // All 5 corruption / failure modes from Manager B MUST set partialFailure=true and preserve m2/B telemetry!
        for (mode in listOf("truncated", "malformed", "corrupt_entry", "missing_field", "null_machines")) {
            mgrBMode = mode
            val seq = ctrlHttp.startDashboardMetricsOrderSeqForTest()
            val out = parCoord.fetchDashboardWithPartialTracking(httpGen, "http://127.0.0.1:18499", "tok", fakeClient, { true })
            assertTrue("Mode '$mode' must set partialFailure=true", out.partialFailure)
            assertTrue("Mode '$mode' must not return bogus metrics", out.machines.isEmpty())
            synchronized(ctrlHttp.runtimeForTest().hubStorageLock) {
                parCoord.applyParityResultLocked(httpGen, seq, fullMetrics = out.machines, freshlyDecodedIds = out.freshlyDecodedIds, partialDashboardFailure = out.partialFailure)
            }
            assertEquals("Mode '$mode' must preserve m2/B telemetry", 41.0, ctrlHttp.state.value.hubParity.machineMetrics["m2"]?.latest?.cpu)
        }

        // Valid membership with malformed optional `latest` sample MUST still decode without partialFailure!
        mgrBMode = "bad_optional"
        val outOpt = parCoord.fetchDashboardWithPartialTracking(httpGen, "http://127.0.0.1:18499", "tok", fakeClient, { true })
        assertFalse("Malformed optional sample field must preserve WireSerializer tolerance", outOpt.partialFailure)
        assertTrue("m2" in outOpt.machines)

        // 4) Round 17 P2: Three-owner sequence — Deploy error + preserved Reconnected + Remove(restartRequired=true):
        //    dismissing Deploy error must surface Reconnected alongside persistent restartRequired=true (never masked)!
        val hThreeOwner = Harness(
            SpatialUiState(
                workspaceMode = WorkspaceMode.Live("hub-1", "http://127.0.0.1:18499", ConnectionState.Online),
                hubFeatures = setOf("machine_remove"),
                machines = listOf(m1A),
                machineManagement = SpatialMachineManagementState(hubGeneration = 84L),
            ),
        )
        hThreeOwner.wire.deployHandler = { throw HubFailure(HubError.Timeout, detail = "read timed out") }
        hThreeOwner.wire.removeHandler = { MachineRemoveResult(restartRequired = true) }
        hThreeOwner.coordinator.deployMachine("m1", expectedHubGen = 84L, expectedManagerOwner = "manager-a")
        timed { hThreeOwner.coordinator.awaitActiveJobsForTest() }
        hThreeOwner.coordinator.reconnectMachine("m1", expectedHubGen = 84L, expectedManagerOwner = "manager-a")
        timed { hThreeOwner.coordinator.awaitActiveJobsForTest() }
        hThreeOwner.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = false)))
        hThreeOwner.applyAuthoritativeRosterLocked(listOf(m1A.copy(online = true)))
        val depErrToken = hThreeOwner.state.value.machineManagement.forMachine("m1").feedback!!.token
        assertEquals(SpatialMachineErrorKind.Offline, hThreeOwner.state.value.machineManagement.forMachine("m1").feedback?.errorKind)
        // Removal succeeds with restartRequired = true!
        hThreeOwner.coordinator.openRemoveConfirm("m1", expectedHubGen = 84L, expectedManagerOwner = "manager-a")
        hThreeOwner.coordinator.confirmRemove("m1", hThreeOwner.state.value.machineManagement.removePrompt!!.confirmToken, expectedHubGen = 84L)
        timed { hThreeOwner.coordinator.awaitActiveJobsForTest() }
        assertTrue(hThreeOwner.state.value.machineManagement.forMachine("m1").restartRequired)
        assertNull(
            "restartRequired must not duplicate RemovedRestartRequired into dismissible Remove feedback slot",
            hThreeOwner.state.value.machineManagement.forMachine("m1").feedbackByOwner[persona.spacepro.state.SpatialMachineFeedbackOwner.Remove],
        )
        // Dismiss Deploy error -> preserved Reconnected notice MUST surface immediately alongside persistent restartRequired!
        hThreeOwner.coordinator.dismissMachineFeedback("m1", expectedFeedbackToken = depErrToken, expectedHubGen = 84L)
        assertTrue(hThreeOwner.state.value.machineManagement.forMachine("m1").restartRequired)
        assertEquals(
            "Preserved Reconnected notice must remain accessible after dismissing Deploy error under restartRequired",
            SpatialMachineNoticeKind.Reconnected,
            hThreeOwner.state.value.machineManagement.forMachine("m1").feedback?.noticeKind,
        )
        // Dismiss Reconnected -> dismissible feedback clears cleanly while persistent restartRequired remains true!
        val recTok = hThreeOwner.state.value.machineManagement.forMachine("m1").feedback!!.token
        hThreeOwner.coordinator.dismissMachineFeedback("m1", expectedFeedbackToken = recTok, expectedHubGen = 84L)
        assertNull(hThreeOwner.state.value.machineManagement.forMachine("m1").feedback)
        assertTrue(hThreeOwner.state.value.machineManagement.forMachine("m1").restartRequired)
        assertEquals(0, hThreeOwner.coordinator.trackedBookkeepingSizeForTest())
    }
}
