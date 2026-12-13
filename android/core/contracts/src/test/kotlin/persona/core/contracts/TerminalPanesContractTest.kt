package persona.core.contracts

import kotlinx.coroutines.flow.flowOf
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.encodeToString
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.AgentLauncher
import persona.core.contracts.api.MAX_TAB_LABEL_LENGTH
import persona.core.contracts.api.NewPaneTab
import persona.core.contracts.api.PaneAbilities
import persona.core.contracts.api.PaneAgentResult
import persona.core.contracts.api.PaneGitOp
import persona.core.contracts.api.PaneGitResult
import persona.core.contracts.api.PaneHost
import persona.core.contracts.api.PaneSplitDirection
import persona.core.contracts.api.PaneSplitResult
import persona.core.contracts.api.PanesResponse
import persona.core.contracts.api.TerminalPanes
import persona.core.contracts.api.normalizeTabLabel

class TerminalPanesContractTest {
    @Test fun decodesFullPartialEmptyAndLegacyAbilities() {
        val raw = """
            {
              "hosts": [
                {
                  "kind": "herdr",
                  "stream": true,
                  "control": true,
                  "new_tab": true,
                  "worktree": true,
                  "abilities": {
                    "rename": true,
                    "close_pane": true,
                    "split": true,
                    "close_tab": true,
                    "git": true,
                    "run_here": true
                  }
                },
                {
                  "kind": "orca",
                  "new_tab": true,
                  "worktree": true,
                  "abilities": {
                    "rename": true,
                    "split": true,
                    "close_tab": true
                  }
                },
                {
                  "kind": "herdr",
                  "abilities": {}
                },
                {
                  "kind": "orca",
                  "new_tab": true
                },
                {
                  "kind": "tern",
                  "abilities": null
                }
              ]
            }
        """.trimIndent()

        val decoded = JsonCodec.decodeFromString<PanesResponse>(raw)
        assertEquals(5, decoded.hosts.size)

        val full = decoded.hosts[0]
        assertTrue(full.worktree)
        assertEquals(
            PaneAbilities(rename = true, closePane = true, split = true, closeTab = true, git = true, runHere = true),
            full.abilities,
        )

        val partial = decoded.hosts[1]
        assertTrue(partial.worktree)
        assertEquals(
            PaneAbilities(rename = true, closePane = false, split = true, closeTab = true, git = false, runHere = false),
            partial.abilities,
        )

        val emptyObject = decoded.hosts[2]
        assertNotNull("empty {} must decode as non-null all-false PaneAbilities", emptyObject.abilities)
        assertEquals(PaneAbilities(), emptyObject.abilities)
        assertFalse(emptyObject.worktree)

        val legacyOmitted = decoded.hosts[3]
        assertNull("older node omitting abilities must decode as null", legacyOmitted.abilities)

        val explicitNull = decoded.hosts[4]
        assertNull("explicit null abilities must decode as null", explicitNull.abilities)
    }

    @Test fun roundTripsSnakeCaseWireFieldNames() {
        val host = PaneHost(
            kind = "orca",
            newTab = true,
            worktree = true,
            abilities = PaneAbilities(
                rename = true,
                closePane = true,
                split = false,
                closeTab = true,
                git = false,
                runHere = true,
            ),
        )
        val encoded = JsonCodec.encodeToString(PanesResponse(listOf(host)))
        assertTrue(encoded.contains("\"close_pane\":true"))
        assertTrue(encoded.contains("\"close_tab\":true"))
        assertTrue(encoded.contains("\"run_here\":true"))
        assertTrue(encoded.contains("\"worktree\":true"))
        assertEquals(PanesResponse(listOf(host)), JsonCodec.decodeFromString<PanesResponse>(encoded))
    }

    @Test fun decodesSplitAgentAndGitActionResults() {
        val split = JsonCodec.decodeFromString<PaneSplitResult>("""{"pane":"w1:p5","terminal":"pane:w1:p5"}""")
        assertEquals(PaneSplitResult("w1:p5", "pane:w1:p5"), split)

        val agent = JsonCodec.decodeFromString<PaneAgentResult>("""{"session_id":"sess-42"}""")
        assertEquals("sess-42", agent.sessionId)
        assertEquals("", JsonCodec.decodeFromString<PaneAgentResult>("{}").sessionId)

        val git = JsonCodec.decodeFromString<PaneGitResult>(
            """{"op":"pull","outcome":"pulled","message":"Pulled the latest commits","output":"Fast-forward"}""",
        )
        assertEquals(PaneGitResult("pull", PaneGitResult.OUTCOME_PULLED, "Pulled the latest commits", "Fast-forward"), git)
        assertEquals(PaneGitResult(), JsonCodec.decodeFromString<PaneGitResult>("{}"))
    }

    @Test fun normalizesTabLabelsAndChecksDefaultStubCompatibility() = runBlocking {
        assertEquals("build logs", normalizeTabLabel("  build \n\t logs  "))
        assertEquals("", normalizeTabLabel("   \n\t  "))
        assertEquals(80, MAX_TAB_LABEL_LENGTH)

        // Minimal TerminalPanes fake must remain source-compatible and fail clearly on unimplemented actions.
        val minimal = object : TerminalPanes {
            override val available = flowOf(true)
            override suspend fun panes(machineId: String) = PanesResponse()
            override suspend fun newTab(machineId: String, workspaceId: String, kind: String?, cwd: String?) =
                NewPaneTab("p1", "pane:p1")
        }
        assertTrue(minimal.canWrite("m1"))
        assertTrue(runCatching { minimal.splitPane("m1", "p1", PaneSplitDirection.Right) }.exceptionOrNull() is IllegalStateException)
        assertTrue(runCatching { minimal.runAgentInPane("m1", "p1", "claude") }.exceptionOrNull() is IllegalStateException)
        assertTrue(runCatching { minimal.gitPaneAction("m1", PaneGitOp.Fetch, pane = "p1") }.exceptionOrNull() is IllegalStateException)
        assertTrue(runCatching { minimal.closeTab("m1", "t1") }.exceptionOrNull() is IllegalStateException)
        assertTrue(runCatching { minimal.renameTab("m1", "t1", "logs") }.exceptionOrNull() is IllegalStateException)
    }

    @Test fun launcherRunHereFollowsWebLaunchableHereRules() {
        val claude = JsonCodec.decodeFromString<AgentLauncher>("""{"name":"claude","agent":"claude"}""")
        val codexRunHere = JsonCodec.decodeFromString<AgentLauncher>("""{"name":"codex","agent":"codex","run_here":true}""")
        val codexLegacy = JsonCodec.decodeFromString<AgentLauncher>("""{"name":"codex","agent":"codex"}""")
        val claudeDesktop = JsonCodec.decodeFromString<AgentLauncher>("""{"name":"claude-desktop","agent":"claude","source":"claude_desktop","run_here":true}""")
        val codexApp = JsonCodec.decodeFromString<AgentLauncher>("""{"name":"codex-app","agent":"codex","source":"codex_app","run_here":true}""")

        assertTrue(claude.canRunHere)
        assertTrue(codexRunHere.runHere && codexRunHere.canRunHere)
        assertFalse(codexLegacy.runHere)
        assertFalse(codexLegacy.canRunHere)
        assertFalse(claudeDesktop.canRunHere)
        assertFalse(codexApp.canRunHere)
    }
}
