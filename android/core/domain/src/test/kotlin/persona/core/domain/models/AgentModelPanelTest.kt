package persona.core.domain.models

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AgentState
import persona.core.contracts.BuiltinDrivers
import persona.core.contracts.DriverBehaviorsWire
import persona.core.contracts.DriverDescriptorWire
import persona.core.contracts.DriverEffortLevel
import persona.core.contracts.DriverFamily
import persona.core.contracts.DriverRuntimeWire
import persona.core.contracts.PendingSwitch
import persona.core.contracts.QueuedModel
import persona.core.contracts.Session
import persona.core.contracts.ServiceTier
import persona.core.contracts.SessionCapabilities
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.AgentModel
import persona.core.contracts.api.ChatAction
import persona.core.contracts.api.LauncherModels
import persona.core.contracts.generated.AgentPhase
import persona.core.contracts.generated.AgentView
import persona.core.contracts.generated.ReasonBackground
import persona.core.contracts.generated.ReasonTurn

/**
 * An Agent chat's pill and panel (the web's `lib/session-panel.test.ts`, #5055): the providers, the switch to another
 * launcher only on a hub with `launcher_switch`, what a pick sends and the pending switch the pill and the panel show.
 */
class AgentModelPanelTest {
    private val agent = Session(machineId = "m1", sessionId = "s1", agent = "claude", launcher = "example", model = "claude-opus-5-5",
        effort = "high", status = "idle", state = "idle", paneId = "w1:p1")
    private val launchers = listOf(AgentLauncher("example"), AgentLauncher("work", displayName = "Work"), AgentLauncher("cx", agentType = "codex"))
    private val lists = mapOf(
        "example" to LauncherModels("claude", listOf(AgentModel("default", "Default", resolved = "claude-opus-5-5", isDefault = true),
            AgentModel("opus", "Opus 5.5", resolved = "claude-opus-5-5", efforts = listOf("low", "high")), AgentModel("sonnet", "Sonnet 4.5"))),
        "work" to LauncherModels("claude", listOf(AgentModel("default", "Default", isDefault = true), AgentModel("glm-5.3", "GLM 5.3"))),
        "cx" to LauncherModels("codex", listOf(AgentModel("gpt-5.5", "GPT-5.5"))),
    )
    private fun read(name: String) = ModelList(read = true, list = lists[name])
    private val switching = setOf(AgentModelPanel.LAUNCHER_SWITCH)

    @Test fun desktopEffortComesFromTheSession() {
        val list = LauncherModels("claude", listOf(AgentModel("opus", "Opus", efforts = listOf("low", "high"), defaultEffort = "high")))
        fun shown(effort: String?): String {
            val session = agent.copy(sourceKind = "claude_desktop", model = "opus", paneId = null, effort = effort)
            val panel = AgentModelPanel.panel(session, launchers, { ModelList(read = true, list = list) }, emptySet())
            val provider = panel.providers.first()
            val model = provider.models!!.single()
            assertTrue(model.sessionEffortOnly)
            val setup = ModelPanel.rowSetup(provider, model, panel.state, PanelOverride(effort = "low"))
            return PanelRow("current", PanelRow.Kind.Model, provider, model, setup, current = true).shownEffort
        }
        assertEquals("", shown(null))
        assertEquals("high", shown("high"))
        // #26575: "auto" means the model decides and is never shown as an effort level of its own.
        assertEquals("", shown("auto"))
    }

    @Test fun anotherLauncherIsOffWithoutTheSwitch() {
        val panel = AgentModelPanel.panel(agent, launchers, ::read, emptySet())
        assertEquals(listOf("example", "work", "cx"), panel.providers.map { it.id })
        assertNull(panel.providers[0].unavailable)
        assertEquals(PanelReason.OtherProvider, panel.providers[1].unavailable)
        assertEquals(PanelReason.OtherEngine("claude", "codex"), panel.providers[2].unavailable)
        assertEquals("Work", panel.providers[1].name)
        // what runs: the alias row that stands for it, not the default entry
        assertEquals(PanelConfig("example", "opus", "high"), panel.state.current)
        assertEquals(listOf("example"), panel.state.recommended)
        assertNull(AgentModelPanel.pickPlan(agent, PanelConfig("work", "glm-5.3"), { lists[it] }, emptySet()))
    }

    @Test fun withTheSwitchAnotherLauncherOfTheEngineIsAPickForTheNextMessage() {
        val panel = AgentModelPanel.panel(agent, launchers, ::read, switching)
        assertNull(panel.providers[1].unavailable)
        assertTrue(panel.providers[1].typable)
        assertEquals("another engine still needs a new conversation", PanelReason.OtherEngine("claude", "codex"), panel.providers[2].unavailable)
        assertEquals(listOf(ModeStep.Launcher("work", from = "example", model = "glm-5.3", effort = "high")),
            AgentModelPanel.pickPlan(agent, PanelConfig("work", "glm-5.3", "high"), { lists[it] }, switching))
        // its default entry sends no model
        assertEquals(listOf(ModeStep.Launcher("work", from = "example")),
            AgentModelPanel.pickPlan(agent, PanelConfig("work", "default"), { lists[it] }, switching))
        // not for an Agent whose model can't be switched (offline, a Persona chat, Codex)
        assertNull(AgentModelPanel.pickPlan(agent.copy(status = "offline", state = "offline"), PanelConfig("work", "glm-5.3"), { lists[it] }, switching))
        assertFalse(AgentModelPanel.switchesLauncher(agent.copy(assistant = true), switching))
        assertFalse(AgentModelPanel.switchesLauncher(agent.copy(agent = "codex"), switching))
    }

    @Test fun theOtherEngineIsSupportedInBothDirectionsOnlyWithTheFeature() {
        val features = setOf(AgentModelPanel.ENGINE_SWITCH)
        val pick = PanelConfig("cx", "gpt-5.5")
        val claude = AgentModelPanel.panel(agent, launchers, ::read, features)
        assertNull(claude.providers.single { it.id == "cx" }.unavailable)
        assertEquals(PanelReason.OtherProvider, claude.providers.single { it.id == "work" }.unavailable)
        val step = ModeStep.Launcher("cx", "example", "gpt-5.5", agent = "codex")
        assertEquals(listOf(step), AgentModelPanel.pickPlan(agent, pick, { lists[it] }, features, launchers))
        assertTrue(AgentModelPanel.needsEngineConfirmation(agent, step))
        val pending = agent.copy(pendingSwitch = PendingSwitch("cx", "gpt-5.5", agent = "codex"))
        assertFalse(AgentModelPanel.needsEngineConfirmation(pending, step))
        assertEquals(emptyList<ModeStep>(), AgentModelPanel.pickPlan(pending, pick, { lists[it] }, features, launchers))
        assertEquals(PanelNote.Engine, AgentModelPanel.panel(pending, launchers, ::read, features).state.note)
        assertEquals(PillSetup("codex", "cx", AgentModelPanel.modelLabel("gpt-5.5")), AgentModelPanel.pendingPill(pending, ::read, launchers, "Default"))
        assertEquals(listOf(ModeStep.Launcher("example", "example")),
            AgentModelPanel.pickPlan(pending, PanelConfig("example", "opus", "high"), { lists[it] }, features, launchers))

        val codex = agent.copy(agent = "codex", launcher = null, model = "gpt-5.5")
        assertEquals(listOf(ModeStep.Launcher("example", "codex", "opus", agent = "claude")),
            AgentModelPanel.pickPlan(codex, PanelConfig("example", "opus"), { lists[it] }, features, launchers))
        assertNull(AgentModelPanel.pickPlan(codex, PanelConfig("example", "opus"), { lists[it] }, switching, launchers))
    }

    @Test fun unsupportedOrBusySessionsCannotScheduleAHandoff() {
        val features = setOf(AgentModelPanel.ENGINE_SWITCH)
        val codex = agent.copy(agent = "codex", launcher = "cx")
        val pick = PanelConfig("example", "opus")
        val unsupported = listOf(
            codex.copy(assistant = true),
            codex.copy(archived = true),
            codex.copy(awaitingFirstMessage = true),
            codex.copy(spaceKind = "codex_app"),
            codex.copy(paneId = null),
            codex.copy(sourceKind = "codex_app_server"),
            codex.copy(sourceKind = "runtime"),
            codex.copy(state = "offline"),
            codex.copy(capabilities = SessionCapabilities(send = false)),
            codex.copy(state = "working"),
            codex.copy(state = "needs_you"),
        )
        for (session in unsupported) {
            assertNull("unexpected pick for $session", AgentModelPanel.pickPlan(session, pick, { lists[it] }, features, launchers))
        }
        assertNull(AgentModelPanel.pickPlan(agent, PanelConfig("ghost", "gpt-5.5"), { lists["cx"] }, features, launchers))
    }

    @Test fun aLauncherThatFixesItsModelTakesOnlyItsDefault() {
        val locked = lists + ("work" to lists.getValue("work").copy(locked = "--model is set"))
        val panel = AgentModelPanel.panel(agent, launchers, { ModelList(read = true, list = locked[it]) }, switching)
        assertEquals(listOf("default"), panel.providers[1].models?.map { it.id })
        assertNull(AgentModelPanel.pickPlan(agent, PanelConfig("work", "glm-5.3"), { locked[it] }, switching))
    }

    @Test fun theOwnLauncherSwitchesAtOnceInOrder() {
        assertEquals(listOf(ModeStep.Model("sonnet")),
            AgentModelPanel.pickPlan(agent, PanelConfig("example", "sonnet"), { lists[it] }, emptySet()))
        assertEquals(listOf(ModeStep.Model("sonnet"), ModeStep.Effort("low")),
            AgentModelPanel.pickPlan(agent, PanelConfig("example", "sonnet", "low"), { lists[it] }, emptySet()))
        // the model that runs, picked again with its effort: nothing to send
        assertEquals(emptyList<ModeStep>(), AgentModelPanel.pickPlan(agent, PanelConfig("example", "opus", "high"), { lists[it] }, emptySet()))
        // a waiting switch is dropped first, by naming the own launcher
        val waiting = agent.copy(pendingSwitch = PendingSwitch("work", "glm-5.3"))
        assertEquals(listOf(ModeStep.Launcher("example", "example")),
            AgentModelPanel.pickPlan(waiting, PanelConfig("example", "opus", "high"), { lists[it] }, switching))
        // an id typed by hand goes as it is; one the hub would refuse doesn't
        assertEquals(listOf(ModeStep.Model("claude-opus-5-6")),
            AgentModelPanel.pickPlan(agent, PanelConfig("example", "claude-opus-5-6"), { lists[it] }, emptySet()))
        assertNull(AgentModelPanel.pickPlan(agent, PanelConfig("example", "two words"), { lists[it] }, emptySet()))
    }

    @Test fun theSameSwitchAgainSendsNothing() {
        val waiting = agent.copy(pendingSwitch = PendingSwitch("work", "glm-5.3", "high"))
        assertEquals(emptyList<ModeStep>(), AgentModelPanel.pickPlan(waiting, PanelConfig("work", "glm-5.3", "high"), { lists[it] }, switching))
    }

    @Test fun aWaitingSwitchIsThePanelsPendingSetupAndItsNote() {
        val waiting = agent.copy(pendingSwitch = PendingSwitch("work", effort = "max"))
        val state = AgentModelPanel.panel(waiting, launchers, ::read, switching).state
        assertEquals(PanelConfig("work", "default", "max"), state.pending)
        assertEquals(PanelNote.Pending("Work"), state.note)
        val pill = AgentModelPanel.pendingPill(waiting, ::read, launchers, "Default model")
        assertEquals(PillSetup("claude", "Work", "Default", "max"), pill)
        assertNull("its own launcher is no switch", AgentModelPanel.pendingPill(agent.copy(pendingSwitch = PendingSwitch("example")), ::read, launchers, "x"))
    }

    @Test fun picksWaitWhileTheAgentWorks() {
        val working = agent.copy(status = "working", state = "working")
        assertEquals(PanelReason.Busy, AgentModelPanel.panel(working, launchers, ::read, switching).state.busy)
        assertNull(AgentModelPanel.panel(agent, launchers, ::read, switching).state.busy)
    }

    // #6294 (the web's canSwitchModel): a runtime's session switches its model where its node says so, on its own launcher
    // only (POST .../modes {model}, then {effort}); the node moves no runtime's session to another launcher.
    @Test fun aRuntimesSessionSwitchesItsModelWhereItsNodeSays() {
        val paseo = agent.copy(sourceKind = "runtime", paneId = null,
            capabilities = SessionCapabilities(read = true, send = true, interrupt = true, approve = true, model = true))
        assertTrue(AgentModelPanel.canSwitchModel(paseo))
        assertTrue(AgentModelPanel.switches(paseo).first)
        assertFalse(AgentModelPanel.switchesLauncher(paseo, switching))
        assertEquals(listOf(ModeStep.Model("sonnet"), ModeStep.Effort("low")),
            AgentModelPanel.pickPlan(paseo, PanelConfig("example", "sonnet", "low"), { lists[it] }, switching))
        assertNull(AgentModelPanel.pickPlan(paseo, PanelConfig("work", "glm-5.3"), { lists[it] }, switching))
        val panel = AgentModelPanel.panel(paseo, launchers, ::read, switching)
        assertNull(panel.providers.first { it.id == "example" }.unavailable)
        assertEquals(PanelReason.OtherProvider, panel.providers.first { it.id == "work" }.unavailable)
        assertEquals(listOf("example"), panel.state.recommended)
        // The node's no, no sending, not running, or a Persona chat: its model stays.
        assertFalse(AgentModelPanel.canSwitchModel(paseo.copy(capabilities = paseo.capabilities!!.copy(model = false))))
        assertFalse(AgentModelPanel.canSwitchModel(paseo.copy(capabilities = paseo.capabilities!!.copy(send = false))))
        assertFalse(AgentModelPanel.canSwitchModel(paseo.copy(status = "offline", state = "offline")))
        assertFalse(AgentModelPanel.canSwitchModel(paseo.copy(assistant = true)))
        assertEquals(PanelReason.ModelFixed("claude"),
            AgentModelPanel.panel(paseo.copy(capabilities = paseo.capabilities!!.copy(model = false)), launchers, ::read, switching)
                .providers.first { it.id == "example" }.unavailable)
        // An older node says nothing: a session with a source keeps its model, as before; any agent the node says yes for switches.
        assertFalse(AgentModelPanel.canSwitchModel(paseo.copy(capabilities = SessionCapabilities(read = true, send = true))))
        assertTrue(AgentModelPanel.canSwitchModel(paseo.copy(agent = "agy")))
        // Claude Code in a terminal, nothing said: as before.
        assertTrue(AgentModelPanel.canSwitchModel(agent) && AgentModelPanel.switchesLauncher(agent, switching))
    }

    // #8143: Paseo calls every provider but Claude Code and Codex "paseo"; each is an engine of its own, named and marked as
    // itself: the panel never says "paseo", and moving to another provider or to Claude Code needs a new conversation.
    @Test fun eachOfPaseosOtherProvidersIsItsOwnEngine() {
        val caps = SessionCapabilities(read = true, send = true, interrupt = true, approve = true, modes = false, model = true)
        val grok = agent.copy(agent = "paseo", agentLabelHint = "My Grok", launcher = "grok", model = "grok-5", effort = null,
            sourceKind = "runtime", spaceKind = "paseo", paneId = null, capabilities = caps)
        val paseo = listOf(AgentLauncher("claude"), AgentLauncher("grok", agentType = "paseo"), AgentLauncher("kimi", agentType = "paseo"),
            AgentLauncher("codex", agentType = "codex"))
        val models = mapOf("grok" to LauncherModels("paseo", listOf(AgentModel("grok-5", "Grok 5", isDefault = true, efforts = listOf("low", "high")))),
            "kimi" to LauncherModels("paseo", listOf(AgentModel("kimi-k3", "Kimi K3"))))
        assertEquals("grok", AgentModelPanel.engine(grok))
        assertEquals(listOf("claude", "grok", "kimi", "codex"), paseo.map { AgentModelPanel.launcherEngine(it.name, it.agentType) })
        val panel = AgentModelPanel.panel(grok, paseo, { ModelList(read = true, list = models[it]) }, switching)
        assertEquals(listOf("claude", "grok", "kimi", "codex"), panel.providers.map { it.engine })
        assertNull(panel.providers.first { it.id == "grok" }.unavailable)
        assertEquals(PanelReason.OtherEngine("grok", "claude"), panel.providers.first { it.id == "claude" }.unavailable)
        assertEquals(PanelReason.OtherEngine("grok", "kimi"), panel.providers.first { it.id == "kimi" }.unavailable)
        assertEquals(listOf("low", "high"), panel.providers.first { it.id == "grok" }.models?.single()?.efforts)
        assertEquals(PillSetup("grok", "grok", "Grok 5", null), AgentModelPanel.pill(grok, ModelList(read = true, list = models["grok"]), paseo).setup)
        // Its own models and their efforts switch at once.
        assertEquals(listOf(ModeStep.Effort("high")), AgentModelPanel.pickPlan(grok, PanelConfig("grok", "grok-5", "high"), { models[it] }, switching))
        assertNull(AgentModelPanel.pickPlan(grok, PanelConfig("kimi", "kimi-k3"), { models[it] }, switching))
        // What the words call them: its own by its label, the others by their launcher's; Claude Code and Codex keep theirs.
        assertEquals(mapOf("grok" to "My Grok", "kimi" to "kimi"), AgentModelPanel.engineNames(grok, paseo))
        assertEquals(mapOf("grok" to "grok", "kimi" to "kimi"), AgentModelPanel.engineNames(agent, paseo))
        // A row with no launcher at all stays the catch-all, never Claude Code.
        assertEquals("paseo", AgentModelPanel.engine(grok.copy(launcher = null)))
    }

    @Test fun aCodexThreadKeepsItsModel() {
        val codex = agent.copy(agent = "codex", launcher = "cx", model = "gpt-5.5", efforts = listOf("low", "medium", "high"))
        val panel = AgentModelPanel.panel(codex, launchers, ::read, switching)
        assertEquals(PanelReason.ModelFixed("codex"), panel.providers.first { it.id == "cx" }.unavailable)
        assertEquals("its own levels", listOf("low", "medium", "high"), panel.providers.first { it.id == "cx" }.models?.single()?.efforts)
        assertTrue(panel.state.recommended.isEmpty())
    }

    @Test fun thePillNamesWhatRuns() {
        assertEquals(PillView(PillSetup("claude", "example", "Opus 5.5", "high")), AgentModelPanel.pill(agent, read("example"), launchers))
        // before the list: a short form of the id
        assertEquals("Opus 5.5", AgentModelPanel.pill(agent, ModelList(loading = true), null).setup.model)
        val unknown = agent.copy(model = null)
        assertTrue(AgentModelPanel.pill(unknown, ModelList(loading = true), null).loading)
        assertTrue(AgentModelPanel.pill(unknown, ModelList(error = "offline"), null).failed)
    }

    @Test fun aModelTheListLacksStaysListed() {
        val odd = agent.copy(model = "vendor/glm-5.1")
        val own = AgentModelPanel.panel(odd, launchers, ::read, emptySet()).providers.first()
        assertEquals("vendor/glm-5.1", own.models?.last()?.id)
        // while its list is read, what runs is there already
        val reading = AgentModelPanel.panel(agent, launchers, { ModelList(loading = true) }, emptySet()).providers.first()
        assertEquals(listOf("claude-opus-5-5"), reading.models?.map { it.id })
        assertTrue(reading.loading)
    }

    @Test fun aSavedAliasSelectsTheFoldedRowAndSendsNoSecondSwitch() {
        val folded = AgentModel("claude-opus-5-5", "Opus 5.5", aliases = listOf("opus", "fable"), efforts = listOf("low", "high"))
        val own = LauncherModels("claude", listOf(folded, AgentModel("sonnet", "Sonnet 4.5")))
        val saved = agent.copy(model = "opus")
        val panel = AgentModelPanel.panel(saved, launchers, { name -> if (name == "example") ModelList(read = true, list = own) else read(name) }, emptySet())
        assertEquals(PanelConfig("example", "claude-opus-5-5", "high"), panel.state.current)
        assertEquals(listOf("claude-opus-5-5", "sonnet"), panel.providers.first().models?.map { it.id })
        assertEquals(emptyList<ModeStep>(), AgentModelPanel.pickPlan(saved,
            PanelConfig("example", "claude-opus-5-5", "high"), { if (it == "example") own else lists[it] }, emptySet()))
        assertEquals("Opus 5.5", AgentModelPanel.pill(saved, ModelList(read = true, list = own), launchers).setup.model)

        val waiting = saved.copy(pendingSwitch = PendingSwitch("work", "fable"))
        assertEquals("Opus 5.5", AgentModelPanel.pendingPill(waiting, { ModelList(read = true, list = own) }, launchers, "Default")?.model)
    }

    @Test fun switchRefusalsAreTheSwitches() {
        assertTrue(AgentModelPanel.switchRefused(409, "switch_failed"))
        assertFalse(AgentModelPanel.switchRefused(409, "input_draft"))
        assertFalse(AgentModelPanel.switchRefused(400, "switch_stale"))
    }

    @Test fun liveAgentSpeedAdvertisesTiersAndOmitsStandardOrOlderHub() {
        val tiers = listOf(
            persona.core.contracts.ServiceTier("default", "Standard"),
            persona.core.contracts.ServiceTier("priority", "Fast"),
            persona.core.contracts.ServiceTier("ultrafast", "Ultrafast"),
        )
        val codex = agent.copy(
            agent = "codex",
            sourceKind = "codex_app_server",
            launcher = "cx",
            model = "gpt-5.5",
            effort = "high",
            efforts = listOf("low", "medium", "high"),
            capabilities = SessionCapabilities(read = true, send = true),
            serviceTiers = tiers,
        )
        val panel = AgentModelPanel.panel(codex, launchers, ::read, emptySet())
        val cxModel = panel.providers.first { it.id == "cx" }.models!!.single()
        assertEquals(listOf("standard", "fast", "ultrafast"), cxModel.speeds.map { it.id })
        assertNull("pill hides speed at standard/unreported", AgentModelPanel.pill(codex, read("cx"), launchers).setup.speed)
        assertEquals("fast", AgentModelPanel.pill(codex.copy(serviceTier = "priority"), read("cx"), launchers).setup.speed)
        assertEquals("ultrafast", AgentModelPanel.pill(codex.copy(serviceTier = "ultrafast"), read("cx"), launchers).setup.speed)

        // Default standard is omitted; switching speed sends standalone ModeStep.Speed.
        assertEquals(emptyList<ModeStep>(), AgentModelPanel.pickPlan(codex, PanelConfig("cx", "gpt-5.5", "high", speed = "standard"), { lists[it] }, emptySet()))
        assertEquals(listOf(ModeStep.Speed("priority")), AgentModelPanel.pickPlan(codex, PanelConfig("cx", "gpt-5.5", "high", speed = "fast"), { lists[it] }, emptySet()))
        assertEquals(listOf(ModeStep.Speed("default")), AgentModelPanel.pickPlan(codex.copy(serviceTier = "priority"), PanelConfig("cx", "gpt-5.5", "high", speed = "standard"), { lists[it] }, emptySet()))

        // Older hub (no service_tiers): no speeds offered, no speed step emitted.
        val oldCodex = codex.copy(serviceTiers = emptyList())
        assertTrue(AgentModelPanel.panel(oldCodex, launchers, ::read, emptySet()).providers.first { it.id == "cx" }.models!!.single().speeds.isEmpty())
        assertEquals(emptyList<ModeStep>(), AgentModelPanel.pickPlan(oldCodex, PanelConfig("cx", "gpt-5.5", "high", speed = "fast"), { lists[it] }, emptySet()))
    }

    @Test fun terminalAgyResolvesAgyLauncherAndSupportsLiveModelAndEffortSwitching() {
        val agyCatalog = LauncherModels("agy", listOf(
            AgentModel("gemini-4-neon", "Gemini 4 Neon", isDefault = true, efforts = listOf("low", "medium", "high")),
            AgentModel("gemini-4-flash", "Gemini 4 Flash", efforts = listOf("low", "high")),
        ))
        val agyLaunchers = launchers + AgentLauncher("agy", agentType = "agy", displayName = "Antigravity CLI")
        val agyTerminal = Session(
            machineId = "box",
            sessionId = "s-agy-term",
            agent = "agy",
            status = "idle",
            state = "idle",
            paneId = "herdr:w1:p1",
            model = "gemini-4-neon",
            effort = "high",
            efforts = listOf("low", "medium", "high"),
            capabilities = SessionCapabilities(read = true, send = true, modes = false, model = true),
        )
        assertEquals("agy", AgentModelPanel.launcher(agyTerminal))
        assertNull("terminal agy uses default local CLI host", AgentModelPanel.modelHost(agyTerminal))
        assertEquals("agy", AgentModelPanel.modelHost(agyTerminal.copy(sourceKind = "runtime", sourceInstanceId = "agy")))
        assertTrue(AgentModelPanel.canSwitchModel(agyTerminal))
        assertEquals(true to true, AgentModelPanel.switches(agyTerminal))
        assertNull("background-waiting terminal agy is not busy (#14889)", AgentModelPanel.busy(agyTerminal.copy(status = "working", state = "working", backgroundWorking = true, backgroundWaiting = true)))
        assertEquals(PanelReason.Busy, AgentModelPanel.busy(agyTerminal.copy(status = "working", state = "working")))
        assertEquals(PanelReason.Busy, AgentModelPanel.busy(agyTerminal.copy(status = "blocked", state = "needs_you")))
        assertFalse(AgentModelPanel.canSwitchModel(agyTerminal.copy(status = "offline", state = "offline")))
        assertFalse(AgentModelPanel.canSwitchModel(agyTerminal.copy(capabilities = agyTerminal.capabilities!!.copy(model = false))))

        val listFor = { name: String -> if (name == "agy") agyCatalog else lists[name] }
        val panel = AgentModelPanel.panel(agyTerminal, agyLaunchers, { name -> ModelList(read = true, list = listFor(name)) }, emptySet())
        val agyProvider = panel.providers.first { it.id == "agy" }
        assertNull(agyProvider.unavailable)
        assertEquals(listOf("low", "medium", "high"), agyProvider.models!!.first().efforts)
        assertEquals(
            listOf(ModeStep.Model("gemini-4-flash"), ModeStep.Effort("low")),
            AgentModelPanel.pickPlan(agyTerminal, PanelConfig("agy", "gemini-4-flash", "low"), listFor, emptySet()),
        )
    }

    @Test fun backgroundWaitingWithoutBackgroundWorkingAllowsModelEffortAndSpeedSwitching() {
        val tiers = listOf(
            ServiceTier("default", "Standard"),
            ServiceTier("priority", "Fast"),
        )
        val agyCatalog = LauncherModels("agy", listOf(
            AgentModel("gemini-4-neon", "Gemini 4 Neon", isDefault = true, efforts = listOf("low", "high"), serviceTiers = tiers),
            AgentModel("gemini-4-flash", "Gemini 4 Flash", efforts = listOf("low", "high"), serviceTiers = tiers),
        ))
        val agyLaunchers = launchers + AgentLauncher("agy", agentType = "agy", displayName = "Antigravity CLI")
        val listFor = { name: String -> if (name == "agy") agyCatalog else lists[name] }

        // Node/runtime row shape: background_waiting=true with background_working omitted (null).
        val waitingWithoutFlag = Session(
            machineId = "box",
            sessionId = "s-bg-wait",
            agent = "agy",
            status = "working",
            state = "working",
            backgroundWorking = null,
            backgroundWaiting = true,
            paneId = "herdr:w1:p2",
            model = "gemini-4-neon",
            effort = "high",
            efforts = listOf("low", "high"),
            serviceTiers = tiers,
            capabilities = SessionCapabilities(read = true, send = true, modes = false, model = true),
        )
        assertNull("background_waiting without background_working is not busy", AgentModelPanel.busy(waitingWithoutFlag))
        assertNull(
            "panel state clears busy for background-waiting row",
            AgentModelPanel.panel(waitingWithoutFlag, agyLaunchers, { ModelList(read = true, list = listFor(it)) }, emptySet()).state.busy,
        )
        assertEquals(
            listOf(ModeStep.Model("gemini-4-flash"), ModeStep.Effort("low")),
            AgentModelPanel.pickPlan(waitingWithoutFlag, PanelConfig("agy", "gemini-4-flash", "low"), listFor, emptySet()),
        )
        assertEquals(
            listOf(ModeStep.Speed("priority")),
            AgentModelPanel.pickPlan(waitingWithoutFlag, PanelConfig("agy", "gemini-4-neon", "high", speed = "fast"), listFor, emptySet()),
        )

        // View-driven background waiting clears busy even when legacy booleans are absent.
        val viewWaiting = waitingWithoutFlag.copy(
            backgroundWaiting = false,
            view = AgentView(phase = AgentPhase.Working, reason = ReasonBackground(waiting = true), rank = 22),
        )
        assertNull("view reason background(waiting=true) is not busy", AgentModelPanel.busy(viewWaiting))

        // Active non-waiting background work, foreground turn view, explicit background_working=false, and needs_you remain busy.
        assertEquals(
            PanelReason.Busy,
            AgentModelPanel.busy(waitingWithoutFlag.copy(backgroundWorking = true, backgroundWaiting = false)),
        )
        assertEquals(
            PanelReason.Busy,
            AgentModelPanel.busy(waitingWithoutFlag.copy(backgroundWorking = false, backgroundWaiting = true)),
        )
        assertEquals(
            PanelReason.Busy,
            AgentModelPanel.busy(viewWaiting.copy(view = AgentView(phase = AgentPhase.Working, reason = ReasonBackground(waiting = null), rank = 21))),
        )
        assertEquals(
            PanelReason.Busy,
            AgentModelPanel.busy(waitingWithoutFlag.copy(view = AgentView(phase = AgentPhase.Working, reason = ReasonTurn(), rank = 20))),
        )
        assertEquals(
            PanelReason.Busy,
            AgentModelPanel.busy(waitingWithoutFlag.copy(status = "blocked", state = "needs_you")),
        )
    }

    @Test fun stoppedClaudeTerminalSessionAllowsModelAndEffortForNextStartWithoutLauncherSwitch() {
        val stopped = agent.copy(
            status = "offline",
            state = "offline",
            capabilities = SessionCapabilities(read = true, terminal = true),
        )
        assertTrue(AgentModelPanel.canSwitchModel(stopped))
        assertEquals(true to true, AgentModelPanel.switches(stopped))
        assertFalse(AgentModelPanel.switchesLauncher(stopped, switching))
        assertFalse(AgentModelPanel.switchesEngine(stopped, setOf(AgentModelPanel.ENGINE_SWITCH)))

        val panel = AgentModelPanel.panel(stopped, launchers, ::read, switching)
        assertEquals(PanelNote.NextStart, panel.state.note)
        assertNull(panel.providers.first { it.id == "example" }.unavailable)
        assertEquals(PanelReason.OtherProvider, panel.providers.first { it.id == "work" }.unavailable)
        assertEquals(
            listOf(ModeStep.Model("sonnet"), ModeStep.Effort("low")),
            AgentModelPanel.pickPlan(stopped, PanelConfig("example", "sonnet", "low"), { lists[it] }, switching),
        )
        assertNull(AgentModelPanel.pickPlan(stopped, PanelConfig("work", "glm-5.3"), { lists[it] }, switching))

        // Partial and full capability refusals are honored.
        val noModel = stopped.copy(capabilities = SessionCapabilities(read = true, terminal = true, model = false))
        assertFalse(AgentModelPanel.canSwitchModel(noModel))
        assertEquals(false to true, AgentModelPanel.switches(noModel))
        val noModes = stopped.copy(capabilities = SessionCapabilities(read = true, terminal = true, modes = false))
        assertEquals(true to false, AgentModelPanel.switches(noModes))
        val neither = stopped.copy(capabilities = SessionCapabilities(read = true, terminal = true, modes = false, model = false))
        assertEquals(false to false, AgentModelPanel.switches(neither))

        // Non-Claude, desktop, sourced, assistant, and archived stopped sessions remain non-editable.
        val blocked = listOf(
            stopped.copy(agent = "codex", sourceKind = "codex_history"),
            stopped.copy(agent = "codex"),
            stopped.copy(agentSurface = "desktop"),
            stopped.copy(sourceKind = "runtime"),
            stopped.copy(assistant = true),
            stopped.copy(archived = true),
        )
        for (other in blocked) {
            assertFalse("expected canSwitchModel=false for $other", AgentModelPanel.canSwitchModel(other))
            assertEquals(false to false, AgentModelPanel.switches(other))
        }
    }

    @Test fun driverDescriptorControlsEngineEffortsAndTypedModelWithoutDefaultingUnknownToClaude() {
        val futureDriver = DriverDescriptorWire(
            family = DriverFamily.Unknown("future-driver"),
            runtimeId = "rt-future",
            displayName = "Future Agent",
            aliases = listOf("future-cli"),
            effortLevels = listOf(DriverEffortLevel.Low, DriverEffortLevel.High, DriverEffortLevel.Unknown("turbo")),
            runtime = DriverRuntimeWire(managed = true),
            behaviors = DriverBehaviorsWire(modelCatalog = true),
        )
        val futureSession = Session(
            machineId = "m1", sessionId = "s-future", agent = null, launcher = "future-cli",
            model = "future-1", status = "idle", state = "idle", sourceKind = "runtime",
            capabilities = SessionCapabilities(read = true, send = true, model = true),
            driver = futureDriver,
        )
        assertEquals("rt-future", AgentModelPanel.engine(futureSession))
        assertTrue(AgentModelPanel.typedModelOffered("rt-future", null, futureDriver))
        assertFalse(AgentModelPanel.typedModelOffered("rt-future", null, futureDriver.copy(runtime = DriverRuntimeWire(managed = false))))
        assertFalse(AgentModelPanel.typedModelOffered("traex", null, BuiltinDrivers.Traex))

        val futureLaunchers = listOf(AgentLauncher("future-cli", agentType = "future-driver", driver = futureDriver))
        val panel = AgentModelPanel.panel(futureSession, futureLaunchers, { ModelList(read = true, list = null) }, emptySet())
        val provider = panel.providers.single()
        assertEquals("rt-future", provider.engine)
        assertEquals("Future Agent", provider.name)
        assertTrue(provider.typable)
        // Unknown effort token "turbo" is filtered out; known descriptor efforts survive.
        assertEquals(listOf("low", "high"), provider.models?.single()?.efforts)
    }

    // #33387 review P2: a shared descriptor runtime_id such as "paseo" must not collapse distinct Paseo providers
    // (grok, kimi) into one engine; each stays keyed by its launcher id so cross-provider switches keep the engine flow.
    @Test fun paseoProvidersKeepPerProviderEngineEvenWithSharedDescriptorRuntimeId() {
        val paseoRuntime = DriverDescriptorWire(
            family = DriverFamily.Unknown("paseo-provider"),
            runtimeId = "paseo",
            displayName = "Paseo",
        )
        val grok = Session(
            machineId = "m1", sessionId = "grok-1", agent = "paseo", launcher = "grok",
            agentLabelHint = "My Grok", status = "idle", state = "idle", sourceKind = "runtime",
            capabilities = SessionCapabilities(read = true, send = true), driver = paseoRuntime,
        )
        val kimi = grok.copy(sessionId = "kimi-1", launcher = "kimi", agentLabelHint = "Kimi")

        assertEquals("grok", AgentModelPanel.engine(grok))
        assertEquals("kimi", AgentModelPanel.engine(kimi))
        assertNotEquals(AgentModelPanel.engine(grok), AgentModelPanel.engine(kimi))
        assertEquals("grok", AgentModelPanel.launcherEngine("grok", "paseo", paseoRuntime))
        assertEquals("kimi", AgentModelPanel.launcherEngine("kimi", "paseo", paseoRuntime))

        // The panel groups the two providers under distinct engines despite the shared runtime id.
        val launchers = listOf(
            AgentLauncher("grok", agentType = "paseo", driver = paseoRuntime),
            AgentLauncher("kimi", agentType = "paseo", driver = paseoRuntime),
        )
        val panel = AgentModelPanel.panel(
            grok, launchers,
            { ModelList(read = true, list = LauncherModels("paseo", listOf(AgentModel("grok-5", "Grok 5")))) },
            emptySet(),
        )
        assertEquals(listOf("grok", "kimi"), panel.providers.map { it.engine })
    }

    // ------------------------------------------------------------------ model queue while the Agent works

    private val queueCatalog = LauncherModels("claude", listOf(
        AgentModel("opus", "Opus 5.5", resolved = "claude-opus-5-5", efforts = listOf("low", "high")),
        AgentModel("sonnet", "Sonnet 4.5", efforts = listOf("low", "high")),
        AgentModel("haiku", "Haiku 5.5", efforts = listOf("low", "high")),
    ))
    private val queueLaunchers = listOf(AgentLauncher("example"), AgentLauncher("work", displayName = "Work"))
    private fun queueListFor(name: String) = if (name == "example") queueCatalog else lists[name]
    private fun queueRead(name: String) = ModelList(read = true, list = queueListFor(name))
    private val queueCaps = SessionCapabilities(model = true, modelQueue = true)

    @Test fun aWorkingAgentQueuesADifferentModelAndTheRunningOneCancelsIt() {
        val working = agent.copy(status = "working", state = "working", capabilities = queueCaps)
        assertTrue(AgentModelPanel.queuesModel(working))
        assertTrue(AgentModelPanel.queuesModelNow(working))
        assertNull(AgentModelPanel.busy(working))
        val panel = AgentModelPanel.panel(working, queueLaunchers, ::queueRead, emptySet())
        assertNull(panel.state.busy)
        assertEquals(PanelConfig("example", "opus", "high"), panel.state.current)
        assertNull(panel.state.pending)
        // another model waits for the turn's end in one request carrying its effort
        assertEquals(listOf(ModeStep.Model("sonnet", queue = true)),
            AgentModelPanel.pickPlan(working, PanelConfig("example", "sonnet"), ::queueListFor, emptySet()))
        assertEquals(listOf(ModeStep.Model("sonnet", effort = "low", queue = true)),
            AgentModelPanel.pickPlan(working, PanelConfig("example", "sonnet", "low"), ::queueListFor, emptySet()))
        // the model it runs with no pick waiting: nothing to send
        assertEquals(emptyList<ModeStep>(),
            AgentModelPanel.pickPlan(working, PanelConfig("example", "opus", "high"), ::queueListFor, emptySet()))
        // a different effort on the running model goes alone
        assertEquals(listOf(ModeStep.Effort("low")),
            AgentModelPanel.pickPlan(working, PanelConfig("example", "opus", "low"), ::queueListFor, emptySet()))

        // picking the running model drops the pick that waits, then takes the effort picked with it
        val waiting = working.copy(pendingModel = QueuedModel("sonnet", "low", "2026-12-29T10:00:00Z"))
        assertEquals(listOf(ModeStep.Model("", cancelQueued = true)),
            AgentModelPanel.pickPlan(waiting, PanelConfig("example", "opus", "high"), ::queueListFor, emptySet()))
        assertEquals(listOf(ModeStep.Model("", cancelQueued = true), ModeStep.Effort("low")),
            AgentModelPanel.pickPlan(waiting, PanelConfig("example", "opus", "low"), ::queueListFor, emptySet()))
        // picking the very pick that waits sends nothing; a different effort queues the new setup
        assertEquals(emptyList<ModeStep>(),
            AgentModelPanel.pickPlan(waiting, PanelConfig("example", "sonnet", "low"), ::queueListFor, emptySet()))
        assertEquals(listOf(ModeStep.Model("sonnet", effort = "high", queue = true)),
            AgentModelPanel.pickPlan(waiting, PanelConfig("example", "sonnet", "high"), ::queueListFor, emptySet()))
        assertEquals(listOf(ModeStep.Model("haiku", queue = true)),
            AgentModelPanel.pickPlan(waiting, PanelConfig("example", "haiku"), ::queueListFor, emptySet()))
        // a failed pick waits for nothing: choosing it again queues it, choosing the running model drops it
        val failed = waiting.copy(pendingModel = QueuedModel("sonnet", "low", "2026-12-29T10:00:00Z", error = "model unavailable"))
        assertEquals(listOf(ModeStep.Model("sonnet", effort = "low", queue = true)),
            AgentModelPanel.pickPlan(failed, PanelConfig("example", "sonnet", "low"), ::queueListFor, emptySet()))
        assertEquals(listOf(ModeStep.Model("", cancelQueued = true)),
            AgentModelPanel.pickPlan(failed, PanelConfig("example", "opus", "high"), ::queueListFor, emptySet()))
    }

    @Test fun needsYouQueuesWhileBackgroundWaitingAndOldHubsKeepBusy() {
        val needsYou = agent.copy(status = "blocked", state = "needs_you", capabilities = queueCaps)
        assertTrue(AgentModelPanel.queuesModelNow(needsYou))
        assertNull(AgentModelPanel.busy(needsYou))
        assertEquals(listOf(ModeStep.Model("sonnet", queue = true)),
            AgentModelPanel.pickPlan(needsYou, PanelConfig("example", "sonnet"), ::queueListFor, emptySet()))

        // background-waiting is not foreground work: it switches at once and never queues
        for (waiting in listOf(
            agent.copy(status = "working", state = "working", backgroundWorking = true, backgroundWaiting = true, capabilities = queueCaps),
            agent.copy(status = "working", state = "working", backgroundWaiting = true, capabilities = queueCaps),
            agent.copy(status = "working", state = "working", capabilities = queueCaps,
                view = AgentView(phase = AgentPhase.Working, reason = ReasonBackground(waiting = true), rank = 22)),
        )) {
            assertFalse(AgentModelPanel.queuesModelNow(waiting))
            assertNull(AgentModelPanel.busy(waiting))
            assertEquals(listOf(ModeStep.Model("sonnet")),
                AgentModelPanel.pickPlan(waiting, PanelConfig("example", "sonnet"), ::queueListFor, emptySet()))
        }
        // active background work, a foreground turn and needs_you remain foreground work
        for (busy in listOf(
            agent.copy(status = "working", state = "working", backgroundWorking = true, backgroundWaiting = false, capabilities = queueCaps),
            agent.copy(status = "working", state = "working", capabilities = queueCaps,
                view = AgentView(phase = AgentPhase.Working, reason = ReasonTurn(), rank = 20)),
        )) {
            assertTrue(AgentModelPanel.queuesModelNow(busy))
        }

        // idle: a stale pending_model is cancelled by the running model and replaced by another, never left behind
        val idle = agent.copy(status = "idle", state = "idle", capabilities = queueCaps,
            pendingModel = QueuedModel("sonnet", "low"))
        assertFalse(AgentModelPanel.queuesModelNow(idle))
        assertEquals(listOf(ModeStep.Model("", cancelQueued = true)),
            AgentModelPanel.pickPlan(idle, PanelConfig("example", "opus", "high"), ::queueListFor, emptySet()))
        assertEquals(listOf(ModeStep.Model("haiku", queue = true)),
            AgentModelPanel.pickPlan(idle, PanelConfig("example", "haiku"), ::queueListFor, emptySet()))
        assertEquals(emptyList<ModeStep>(),
            AgentModelPanel.pickPlan(idle, PanelConfig("example", "sonnet", "low"), ::queueListFor, emptySet()))

        // an older hub (null) or a node that says false keeps the busy rule and never receives queue or cancel
        for (cap in listOf(SessionCapabilities(model = true), SessionCapabilities(model = true, modelQueue = false))) {
            val old = agent.copy(status = "working", state = "working", capabilities = cap,
                pendingModel = QueuedModel("sonnet", "low"))
            assertFalse(AgentModelPanel.queuesModel(old))
            assertFalse(AgentModelPanel.queuesModelNow(old))
            assertEquals(PanelReason.Busy, AgentModelPanel.busy(old))
            assertEquals(PanelReason.Busy, AgentModelPanel.panel(old, queueLaunchers, ::queueRead, emptySet()).state.busy)
            val steps = AgentModelPanel.pickPlan(old, PanelConfig("example", "haiku"), ::queueListFor, emptySet())
            assertEquals(listOf(ModeStep.Model("haiku")), steps)
            assertTrue(steps.orEmpty().none { it is ModeStep.Model && (it.queue || it.cancelQueued) })
            val same = AgentModelPanel.pickPlan(old, PanelConfig("example", "opus", "high"), ::queueListFor, emptySet())
            assertTrue(same.orEmpty().none { it is ModeStep.Model && (it.queue || it.cancelQueued) })
        }
    }

    @Test fun idleAndBackgroundWaitingCancelOrReplaceAStalePendingModel() {
        val idle = agent.copy(status = "idle", state = "idle", capabilities = queueCaps)
        val background = listOf(
            idle.copy(status = "working", state = "working", backgroundWorking = true, backgroundWaiting = true),
            idle.copy(status = "working", state = "working", backgroundWaiting = true),
            idle.copy(status = "working", state = "working",
                view = AgentView(phase = AgentPhase.Working, reason = ReasonBackground(waiting = true), rank = 22)),
        )
        for (base in listOf(idle) + background) {
            for (failed in listOf(false, true)) {
                val s = base.copy(pendingModel = QueuedModel("sonnet", "low", "2026-12-29T10:00:00Z",
                    error = if (failed) "model unavailable" else null))
                assertFalse("not foreground work", AgentModelPanel.queuesModelNow(s))
                // selecting the running model sends only the cancel request
                val cancel = AgentModelPanel.pickPlan(s, PanelConfig("example", "opus", "high"), ::queueListFor, emptySet())
                assertEquals(listOf(ModeStep.Model("", cancelQueued = true)), cancel)
                assertEquals(ChatAction.Modes(cancelQueuedModel = true), AgentModelPanel.modesAction(cancel!!.single()))
                // selecting another model replaces the old record with a queued pick, clearing a failed one
                val replace = AgentModelPanel.pickPlan(s, PanelConfig("example", "haiku"), ::queueListFor, emptySet())
                assertEquals(listOf(ModeStep.Model("haiku", queue = true)), replace)
                assertEquals(ChatAction.Modes(model = "haiku", queue = true), AgentModelPanel.modesAction(replace!!.single()))
                // picking the pending setup keeps it only while it has not failed; a failed one is queued again
                val samePending = AgentModelPanel.pickPlan(s, PanelConfig("example", "sonnet", "low"), ::queueListFor, emptySet())
                assertEquals(if (failed) listOf(ModeStep.Model("sonnet", effort = "low", queue = true)) else emptyList(), samePending)
                // a different effort on the pending model replaces it
                val otherEffort = AgentModelPanel.pickPlan(s, PanelConfig("example", "sonnet", "high"), ::queueListFor, emptySet())
                assertEquals(listOf(ModeStep.Model("sonnet", effort = "high", queue = true)), otherEffort)
            }
        }
        // an older hub or a node that says false never receives queue or cancel even with a leftover pending_model
        for (cap in listOf(SessionCapabilities(model = true), SessionCapabilities(model = true, modelQueue = false))) {
            val old = idle.copy(capabilities = cap, pendingModel = QueuedModel("sonnet", "low", error = "model unavailable"))
            val steps = AgentModelPanel.pickPlan(old, PanelConfig("example", "haiku"), ::queueListFor, emptySet())
            assertEquals(listOf(ModeStep.Model("haiku")), steps)
            assertTrue(steps.orEmpty().none { it is ModeStep.Model && (it.queue || it.cancelQueued) })
            val same = AgentModelPanel.pickPlan(old, PanelConfig("example", "opus", "high"), ::queueListFor, emptySet())
            assertTrue(same.orEmpty().none { it is ModeStep.Model && (it.queue || it.cancelQueued) })
        }
    }

    @Test fun aQueuedPickIsShownOnThePanelPillAndSentAlone() {
        val working = agent.copy(status = "working", state = "working", capabilities = queueCaps,
            pendingModel = QueuedModel("sonnet", "low", "2026-12-29T10:00:00Z"))
        val panel = AgentModelPanel.panel(working, queueLaunchers, ::queueRead, emptySet())
        assertNull(panel.state.busy)
        assertEquals(PanelConfig("example", "sonnet", "low"), panel.state.pending)
        assertEquals(QueuedModelView("sonnet", "low", null), AgentModelPanel.queuedModel(working))
        assertEquals(PillSetup("claude", "example", "Sonnet 4.5", "low"),
            AgentModelPanel.queuedPill(working, ::queueRead, queueLaunchers, "Default model"))
        assertEquals(PillSetup("claude", "example", "Default model"),
            AgentModelPanel.queuedPill(working.copy(pendingModel = QueuedModel("default")), ::queueRead, queueLaunchers, "Default model"))
        // a waiting launcher switch takes the pending slot and the pill first
        val switching = working.copy(pendingSwitch = PendingSwitch("work", "glm-5.3", "high"))
        val switchPanel = AgentModelPanel.panel(switching, queueLaunchers, ::queueRead, emptySet())
        assertEquals(PanelConfig("work", "glm-5.3", "high"), switchPanel.state.pending)
        assertEquals(PanelNote.Pending("Work"), switchPanel.state.note)
        assertEquals(PillSetup("claude", "Work", "GLM 5.3", "high"),
            AgentModelPanel.pendingPill(switching, ::queueRead, queueLaunchers, "Default model"))
        // a failed pick keeps its error in the queued model, never as a waiting setup or pending config
        val failed = working.copy(pendingModel = QueuedModel("sonnet", "low", "2026-12-29T10:00:00Z", error = "model unavailable"))
        assertEquals(QueuedModelView("sonnet", "low", "model unavailable"), AgentModelPanel.queuedModel(failed))
        assertNull(AgentModelPanel.queuedPill(failed, ::queueRead, queueLaunchers, "Default model"))
        val failedPanel = AgentModelPanel.panel(failed, queueLaunchers, ::queueRead, emptySet())
        assertNull(failedPanel.state.pending)
        assertNull(failedPanel.state.busy)
        // the queued pick and its cancel stay alone in their POST .../modes action
        val queueAction = AgentModelPanel.modesAction(ModeStep.Model("sonnet", effort = "low", queue = true))
        assertEquals(ChatAction.Modes(model = "sonnet", effort = "low", queue = true), queueAction)
        assertNull(queueAction.launcher)
        assertNull(queueAction.from)
        assertNull(queueAction.permissionMode)
        assertNull(queueAction.ultracode)
        assertNull(queueAction.serviceTier)
        assertNull(queueAction.cancelQueuedModel)
        val cancelAction = AgentModelPanel.modesAction(ModeStep.Model("", cancelQueued = true))
        assertEquals(ChatAction.Modes(cancelQueuedModel = true), cancelAction)
        assertNull(cancelAction.model)
        assertNull(cancelAction.effort)
        assertNull(cancelAction.launcher)
        assertNull(cancelAction.from)
        assertNull(cancelAction.permissionMode)
        assertNull(cancelAction.ultracode)
        assertNull(cancelAction.serviceTier)
        assertNull(cancelAction.queue)
        assertEquals(ChatAction.Modes(model = "sonnet"), AgentModelPanel.modesAction(ModeStep.Model("sonnet")))
    }

    @Test fun aQueuedPickDropsAWaitingSwitchFirstAndCodexReplacesItsNextTurnTarget() {
        val working = agent.copy(status = "working", state = "working", capabilities = queueCaps,
            pendingSwitch = PendingSwitch("work", "glm-5.3", "high"))
        assertEquals(
            listOf(ModeStep.Launcher("example", "example"), ModeStep.Model("sonnet", effort = "low", queue = true)),
            AgentModelPanel.pickPlan(working, PanelConfig("example", "sonnet", "low"), ::queueListFor, switching),
        )
        val keeping = working.copy(pendingModel = QueuedModel("sonnet", "low"))
        assertEquals(listOf(ModeStep.Launcher("example", "example")),
            AgentModelPanel.pickPlan(keeping, PanelConfig("example", "sonnet", "low"), ::queueListFor, switching))

        // Codex keeps the next turn's target in pending_model: a pick replaces it with one plain model+effort request
        val codex = agent.copy(agent = "codex", launcher = "cx", model = "gpt-5.5", effort = "high",
            status = "idle", state = "idle", capabilities = SessionCapabilities(model = true),
            pendingModel = QueuedModel("gpt-5.5", "high"))
        val codexLists = { name: String -> if (name == "cx") LauncherModels("codex", listOf(AgentModel("gpt-5.5", "GPT-5.5"))) else lists[name] }
        assertEquals(listOf(ModeStep.Model("gpt-5.5", effort = "high")),
            AgentModelPanel.pickPlan(codex, PanelConfig("cx", "gpt-5.5", "high"), codexLists, emptySet()))
        assertEquals(listOf(ModeStep.Model("gpt-5.5", effort = "high")),
            AgentModelPanel.pickPlan(codex.copy(status = "working", state = "working"), PanelConfig("cx", "gpt-5.5", "high"), codexLists, emptySet()))
        assertNull(AgentModelPanel.pickPlan(codex.copy(capabilities = SessionCapabilities(model = false)),
            PanelConfig("cx", "gpt-5.5", "high"), codexLists, emptySet()))
        assertEquals(emptyList<ModeStep>(),
            AgentModelPanel.pickPlan(codex.copy(pendingModel = null), PanelConfig("cx", "gpt-5.5", "high"), codexLists, emptySet()))
    }

    // ------------------------------------------------------------------ seeded state machine vs independent oracle

    private enum class QueueCap { Missing, Off, On }
    private enum class QueueActivity { Idle, Working, NeedsYou, BackgroundWaitingFlag, BackgroundWaitingFlagOnly, BackgroundWaitingView, BackgroundWorking, BackgroundTurnView }

    private data class QueueScenario(
        val cap: QueueCap,
        val activity: QueueActivity,
        val runningModel: String = "opus",
        val runningEffort: String? = "high",
        val pendingModel: String? = null,
        val pendingEffort: String? = null,
        val pendingError: String? = null,
        val pendingSwitch: Boolean = false,
        val pickModel: String = "sonnet",
        val pickEffort: String? = null,
    )

    private fun queueScenarioSession(sc: QueueScenario): Session {
        val caps = when (sc.cap) {
            QueueCap.Missing -> SessionCapabilities(model = true)
            QueueCap.Off -> SessionCapabilities(model = true, modelQueue = false)
            QueueCap.On -> SessionCapabilities(model = true, modelQueue = true)
        }
        val base = Session(
            machineId = "m1", sessionId = "q1", agent = "claude", launcher = "example",
            model = sc.runningModel, effort = sc.runningEffort, status = "idle", state = "idle",
            paneId = "w1:p1", capabilities = caps,
            pendingModel = sc.pendingModel?.let { QueuedModel(it, sc.pendingEffort, "2026-12-29T10:00:00Z", sc.pendingError) },
            pendingSwitch = if (sc.pendingSwitch) PendingSwitch("work", "glm-5.3", "high") else null,
        )
        return when (sc.activity) {
            QueueActivity.Idle -> base
            QueueActivity.Working -> base.copy(status = "working", state = "working")
            QueueActivity.NeedsYou -> base.copy(status = "blocked", state = "needs_you")
            QueueActivity.BackgroundWaitingFlag -> base.copy(status = "working", state = "working", backgroundWorking = true, backgroundWaiting = true)
            QueueActivity.BackgroundWaitingFlagOnly -> base.copy(status = "working", state = "working", backgroundWorking = null, backgroundWaiting = true)
            QueueActivity.BackgroundWaitingView -> base.copy(status = "working", state = "working",
                view = AgentView(phase = AgentPhase.Working, reason = ReasonBackground(waiting = true), rank = 22))
            QueueActivity.BackgroundWorking -> base.copy(status = "working", state = "working", backgroundWorking = true, backgroundWaiting = false)
            QueueActivity.BackgroundTurnView -> base.copy(status = "working", state = "working",
                view = AgentView(phase = AgentPhase.Working, reason = ReasonTurn(), rank = 20))
        }
    }

    /** The rules of queuing a model change restated independently of [DefaultModelQueuePolicy], from the protocol. */
    private object QueueOracle {
        private val labels = mapOf("opus" to "Opus 5.5", "sonnet" to "Sonnet 4.5", "haiku" to "Haiku 5.5")

        private fun normalizeEffort(effort: String?): String? =
            effort?.trim()?.takeIf { it.isNotEmpty() && !it.equals("auto", ignoreCase = true) }

        fun backgroundWaiting(s: Session): Boolean {
            if (s.agentState != AgentState.Working) return false
            val view = s.view
            if (view != null) {
                val reason = view.reason
                return reason is ReasonBackground && reason.waiting == true
            }
            return s.backgroundWaiting && s.backgroundWorking != false
        }

        fun foreground(s: Session): Boolean =
            (s.agentState == AgentState.Working && !backgroundWaiting(s)) || s.agentState == AgentState.NeedsYou

        fun queuesModel(s: Session): Boolean = s.capabilities?.modelQueue == true

        fun queuedNow(s: Session): Boolean = queuesModel(s) && foreground(s)

        fun busy(s: Session): PanelReason? = if (!queuesModel(s) && foreground(s)) PanelReason.Busy else null

        fun pending(s: Session): QueuedModelView? =
            s.pendingModel?.let { QueuedModelView(it.model, it.effort, it.error) }

        fun current(s: Session): PanelConfig? {
            val active = s.requestedModel ?: s.model
            val model = active?.takeIf { it.isNotEmpty() } ?: return null
            return PanelConfig("example", model, normalizeEffort(s.effort)).clean()
        }

        fun panelPending(s: Session): PanelConfig? {
            val ps = s.pendingSwitch?.takeIf { it.launcher.isNotEmpty() && it.launcher != "example" }
            if (ps != null) return PanelConfig(ps.launcher, ps.model.orEmpty(), ps.effort).clean()
            val queued = pending(s)?.takeIf { it.error == null && it.model.isNotBlank() } ?: return null
            return PanelConfig("example", queued.model, queued.effort).clean()
        }

        fun queuedPill(s: Session): PillSetup? {
            val queued = pending(s)?.takeIf { it.error == null && it.model.isNotBlank() } ?: return null
            return PillSetup("claude", "example", labels[queued.model] ?: queued.model, normalizeEffort(queued.effort))
        }

        fun steps(s: Session, config: PanelConfig): List<ModeStep>? {
            val active = s.requestedModel ?: s.model
            val picked = config.model
            val same = picked == active
            val effort = normalizeEffort(config.effort)
            val out = mutableListOf<ModeStep>()
            val ps = s.pendingSwitch
            if (ps != null && ps.launcher.isNotEmpty() && ps.launcher != "example") out += ModeStep.Launcher("example", "example")
            val waiting = pending(s)
            val cleaningPending = queuesModel(s) && waiting != null && s.agent != "codex"
            if (queuedNow(s) || cleaningPending) {
                if (!same) {
                    val wait = waiting?.takeIf { it.error == null }
                    if (wait != null && picked.equals(wait.model, ignoreCase = true) && (wait.effort ?: "") == (effort ?: "")) return out
                    out += ModeStep.Model(picked, effort = effort, queue = true)
                    return out
                }
                if (waiting != null) out += ModeStep.Model("", cancelQueued = true)
            }
            if (!same) out += ModeStep.Model(picked)
            if (effort != null && effort != normalizeEffort(s.effort)) out += ModeStep.Effort(effort)
            return out
        }

        fun action(step: ModeStep): ChatAction.Modes = when (step) {
            is ModeStep.Model -> when {
                step.cancelQueued -> ChatAction.Modes(cancelQueuedModel = true)
                step.queue -> ChatAction.Modes(model = step.model, effort = step.effort, queue = true)
                else -> ChatAction.Modes(model = step.model, effort = step.effort)
            }
            is ModeStep.Effort -> ChatAction.Modes(effort = step.effort)
            is ModeStep.Speed -> ChatAction.Modes(serviceTier = step.serviceTier)
            is ModeStep.Launcher -> ChatAction.Modes(launcher = step.launcher, from = step.from, model = step.model, effort = step.effort)
        }
    }

    private fun queueScenarios(): List<QueueScenario> {
        val scenarios = mutableListOf<QueueScenario>()
        for (cap in QueueCap.entries) for (activity in QueueActivity.entries) {
            scenarios += QueueScenario(cap, activity, pickModel = "sonnet")
            scenarios += QueueScenario(cap, activity, pickModel = "sonnet", pickEffort = "low")
            scenarios += QueueScenario(cap, activity, pendingModel = "sonnet", pendingEffort = "low", pickModel = "opus", pickEffort = "high")
            scenarios += QueueScenario(cap, activity, pendingModel = "sonnet", pendingEffort = "low", pickModel = "sonnet", pickEffort = "low")
            scenarios += QueueScenario(cap, activity, pendingModel = "sonnet", pendingEffort = "low",
                pendingError = "model unavailable", pickModel = "sonnet", pickEffort = "low")
            scenarios += QueueScenario(cap, activity, pendingModel = "haiku", pendingEffort = "high",
                pendingSwitch = true, pickModel = "sonnet", pickEffort = "low")
        }
        val random = kotlin.random.Random(20261229L)
        repeat(1200) {
            scenarios += QueueScenario(
                cap = QueueCap.entries[random.nextInt(QueueCap.entries.size)],
                activity = QueueActivity.entries[random.nextInt(QueueActivity.entries.size)],
                runningModel = listOf("opus", "sonnet")[random.nextInt(2)],
                runningEffort = listOf("high", "low", null)[random.nextInt(3)],
                pendingModel = listOf(null, "opus", "sonnet", "haiku")[random.nextInt(4)],
                pendingEffort = listOf(null, "low", "high")[random.nextInt(3)],
                pendingError = listOf(null, "model unavailable")[random.nextInt(2)],
                pendingSwitch = random.nextBoolean(),
                pickModel = listOf("opus", "sonnet", "haiku")[random.nextInt(3)],
                pickEffort = listOf(null, "low", "high")[random.nextInt(3)],
            )
        }
        return scenarios
    }

    private fun queueMismatch(policy: ModelQueuePolicy, scenarios: List<QueueScenario>): String? {
        val listFor = { name: String -> queueListFor(name) }
        val read = { name: String -> queueRead(name) }
        for ((index, sc) in scenarios.withIndex()) {
            val s = queueScenarioSession(sc)
            val config = PanelConfig("example", sc.pickModel, sc.pickEffort)
            fun fail(what: String, got: Any?, want: Any?): String? =
                if (got == want) null else "case $index $sc: $what got=$got want=$want"
            if (!AgentModelPanel.canSwitchModel(s)) return "case $index $sc: fixture cannot switch"
            fail("queuesModel", AgentModelPanel.queuesModel(s, policy), QueueOracle.queuesModel(s))?.let { return it }
            fail("queuesModelNow", AgentModelPanel.queuesModelNow(s, policy), QueueOracle.queuedNow(s))?.let { return it }
            fail("busy", AgentModelPanel.busy(s, policy), QueueOracle.busy(s))?.let { return it }
            fail("queuedModel", AgentModelPanel.queuedModel(s, policy), QueueOracle.pending(s))?.let { return it }
            fail("queuedPill", AgentModelPanel.queuedPill(s, read, queueLaunchers, "Default model", policy), QueueOracle.queuedPill(s))?.let { return it }
            val panel = AgentModelPanel.panel(s, queueLaunchers, read, emptySet(), policy)
            fail("panel.current", panel.state.current, QueueOracle.current(s))?.let { return it }
            fail("panel.pending", panel.state.pending, QueueOracle.panelPending(s))?.let { return it }
            fail("panel.busy", panel.state.busy, QueueOracle.busy(s))?.let { return it }
            val gotSteps = AgentModelPanel.pickPlan(s, config, listFor, emptySet(), policy = policy)
            fail("pickPlan", gotSteps, QueueOracle.steps(s, config))?.let { return it }
            for (step in gotSteps.orEmpty()) {
                val gotAction = AgentModelPanel.modesAction(step, policy)
                fail("modesAction($step)", gotAction, QueueOracle.action(step))?.let { return it }
                if (gotAction.queue == true && (gotAction.cancelQueuedModel != null || gotAction.launcher != null ||
                        gotAction.from != null || gotAction.permissionMode != null || gotAction.ultracode != null ||
                        gotAction.dismissUltracodeLost != null || gotAction.serviceTier != null || gotAction.model.isNullOrBlank())) {
                    return "case $index $sc: queue action mixed fields: $gotAction"
                }
                if (gotAction.cancelQueuedModel == true && (gotAction.queue != null || gotAction.model != null ||
                        gotAction.effort != null || gotAction.launcher != null || gotAction.from != null ||
                        gotAction.permissionMode != null || gotAction.ultracode != null ||
                        gotAction.dismissUltracodeLost != null || gotAction.serviceTier != null)) {
                    return "case $index $sc: cancel action mixed fields: $gotAction"
                }
            }
        }
        return null
    }

    // Mutants of the real production policy (each changes one rule): the oracle checker must catch every one.
    private class AlwaysQueuePolicy : DefaultModelQueuePolicy() {
        override fun queuesModel(s: Session): Boolean = true
    }

    private class BackgroundQueuesPolicy : DefaultModelQueuePolicy() {
        override fun queuedNow(s: Session): Boolean =
            queuesModel(s) && (s.agentState == AgentState.Working || s.agentState == AgentState.NeedsYou)
    }

    private class NoCancelPolicy : DefaultModelQueuePolicy() {
        override fun pick(s: Session, model: String, effort: String?, same: Boolean, listFor: (String) -> LauncherModels?): QueueDecision? =
            if (same) null else super.pick(s, model, effort, same, listFor)
    }

    private class MixedQueueActionPolicy : DefaultModelQueuePolicy() {
        override fun action(step: ModeStep): ChatAction.Modes {
            val action = super.action(step)
            return if (step is ModeStep.Model && step.queue) action.copy(launcher = "work", from = "example") else action
        }
    }

    private class SwallowQueuedErrorPolicy : DefaultModelQueuePolicy() {
        override fun pending(s: Session): QueuedModelView? = super.pending(s)?.copy(error = null)
    }

    private class StalePendingPolicy : DefaultModelQueuePolicy() {
        private var seen = false
        private var first: QueuedModelView? = null
        override fun pending(s: Session): QueuedModelView? {
            if (!seen) {
                first = super.pending(s)
                seen = true
            }
            return first
        }
    }

    private class DropQueueFlagPolicy : DefaultModelQueuePolicy() {
        override fun action(step: ModeStep): ChatAction.Modes =
            if (step is ModeStep.Model && step.queue) ChatAction.Modes(model = step.model, effort = step.effort) else super.action(step)
    }

    private class NoOldHubBusyPolicy : DefaultModelQueuePolicy() {
        override fun busy(s: Session): PanelReason? = null
    }

    private class IdlePendingIgnoredPolicy : DefaultModelQueuePolicy() {
        override fun pick(s: Session, model: String, effort: String?, same: Boolean, listFor: (String) -> LauncherModels?): QueueDecision? =
            if (!queuedNow(s)) null else super.pick(s, model, effort, same, listFor)
    }

    private class FailedPendingKeptOnReplacePolicy : DefaultModelQueuePolicy() {
        override fun pick(s: Session, model: String, effort: String?, same: Boolean, listFor: (String) -> LauncherModels?): QueueDecision? =
            if (!same && !queuedNow(s) && pending(s)?.error != null) null else super.pick(s, model, effort, same, listFor)
    }

    @Test fun modelQueueStateMachineMatchesTheIndependentOracleAndKillsPolicyMutants() {
        val scenarios = queueScenarios()
        var queued = 0
        var cancelled = 0
        var kept = 0
        var oldHubBusy = 0
        var backgroundWaiting = 0
        var failedPending = 0
        var switchDropped = 0
        var stalePendingCleared = 0
        for (sc in scenarios) {
            val s = queueScenarioSession(sc)
            val steps = QueueOracle.steps(s, PanelConfig("example", sc.pickModel, sc.pickEffort)).orEmpty()
            if (steps.any { it is ModeStep.Model && it.queue }) queued++
            if (steps.any { it is ModeStep.Model && it.cancelQueued }) cancelled++
            if (QueueOracle.queuedNow(s) && sc.pickModel != sc.runningModel &&
                steps.none { it is ModeStep.Model && (it.queue || it.cancelQueued) }) kept++
            if (QueueOracle.busy(s) == PanelReason.Busy) oldHubBusy++
            if (s.agentState == AgentState.Working && QueueOracle.backgroundWaiting(s)) backgroundWaiting++
            if (s.pendingModel?.error != null) failedPending++
            if (s.pendingSwitch != null) switchDropped++
            if (s.pendingModel != null && !QueueOracle.queuedNow(s) && QueueOracle.queuesModel(s) &&
                steps.any { it is ModeStep.Model && (it.queue || it.cancelQueued) }) stalePendingCleared++
        }
        assertTrue("queued picks: $queued", queued > 20)
        assertTrue("cancels: $cancelled", cancelled > 10)
        assertTrue("kept picks: $kept", kept > 5)
        assertTrue("old-hub busy: $oldHubBusy", oldHubBusy > 20)
        assertTrue("background-waiting: $backgroundWaiting", backgroundWaiting > 10)
        assertTrue("failed pending: $failedPending", failedPending > 20)
        assertTrue("pending switch dropped: $switchDropped", switchDropped > 10)
        assertTrue("stale pending cleared or replaced: $stalePendingCleared", stalePendingCleared > 10)

        assertNull(queueMismatch(DefaultModelQueuePolicy(), scenarios))

        val mutants: List<Pair<String, () -> ModelQueuePolicy>> = listOf(
            "queues without capabilities.model_queue" to { AlwaysQueuePolicy() },
            "queues while background-waiting" to { BackgroundQueuesPolicy() },
            "never cancels a queued pick on the running model" to { NoCancelPolicy() },
            "mixes launcher/from into a queued request" to { MixedQueueActionPolicy() },
            "swallows pending_model.error" to { SwallowQueuedErrorPolicy() },
            "keeps a stale pending_model across sessions" to { StalePendingPolicy() },
            "drops queue:true from the queued request" to { DropQueueFlagPolicy() },
            "forgets busy on old hubs" to { NoOldHubBusyPolicy() },
            "ignores stale pending_model outside foreground work" to { IdlePendingIgnoredPolicy() },
            "replaces a failed stale pending_model with a plain switch" to { FailedPendingKeptOnReplacePolicy() },
        )
        for ((name, factory) in mutants) {
            val mismatch = queueMismatch(factory(), scenarios)
            assertNotNull("mutant was not caught: $name", mismatch)
        }
    }
}
