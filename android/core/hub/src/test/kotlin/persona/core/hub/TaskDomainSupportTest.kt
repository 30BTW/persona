package persona.core.hub

import java.time.Instant
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.DecisionReview
import persona.core.contracts.JsonCodec
import persona.core.contracts.Supervision
import persona.core.contracts.Todo
import persona.core.contracts.TodoAgent
import persona.core.contracts.TodoAsk
import persona.core.contracts.TodoDecisionLater
import persona.core.contracts.generated.CoreTaskIdle
import persona.core.contracts.generated.CoreTaskIdleReason
import persona.core.contracts.generated.CoreTaskNeeds
import persona.core.contracts.generated.CoreTaskNeedsKind
import persona.core.contracts.generated.CoreTaskPhase
import persona.core.contracts.generated.CoreTaskPriority
import persona.core.contracts.generated.OwnerAsk
import persona.core.contracts.generated.RolePipelineAttentionState
import persona.core.contracts.generated.RolePipelineEffectiveState
import persona.core.contracts.generated.TodoBoardDue
import persona.core.contracts.generated.TodoBoardDueGroup
import persona.core.contracts.generated.TodoBoardDueKey
import persona.core.contracts.generated.TodoDecisionOption
import persona.core.contracts.generated.TodoLine
import persona.core.contracts.generated.TodoLineKey
import persona.core.contracts.generated.TodoListSection
import persona.core.contracts.generated.TodoPhase
import persona.core.contracts.generated.TodoReason
import persona.core.contracts.generated.TodoSummary
import persona.core.contracts.generated.TodoID
import persona.core.domain.tasks.assistantEntries
import persona.core.domain.tasks.isBlockedDecision
import persona.core.domain.tasks.recheckDecision
import persona.core.domain.tasks.trayNeedsYou

class TaskDomainSupportTest {
    private fun raw(json: String) = JsonCodec.parseToJsonElement(json).jsonObject

    private fun richRow(id: String = "t1") = Todo(
        id = id,
        title = "old title",
        notes = "keep notes",
        doneAt = "2026-12-01T00:00:00Z",
        doneBy = "cancelled",
        doneReason = "old cancellation",
        cancelledReason = "old cancellation",
        dueAt = "2026-12-03T00:00:00Z",
        project = "old-project",
        priority = "high",
        quiet = true,
        directionId = "dir-old",
        effectiveDirectionId = "dir-effective-old",
        somedayUntil = "2026-12-30T00:00:00Z",
        agents = listOf(TodoAgent(machineId = "m1", sessionId = "s1", title = "Agent")),
        ask = TodoAsk(askedAt = "2026-12-02T00:00:00Z", question = "Continue?"),
        view = TodoSummary(
            phase = TodoPhase.NeedsYou,
            section = TodoListSection.NeedsYou,
            rank = 17,
            asks = listOf(OwnerAsk(id = "ask-1", kind = "decision", home = "todo")),
        ),
        after = listOf("t0"),
    )

    @Test fun summaryFoldsScalarsWithoutErasingRichFields() {
        val previous = richRow()
        val wire = CoreTaskRowWire(
            id = "t1",
            manager = "work",
            title = "new title",
            phase = CoreTaskPhase.NeedsYou,
            doneAt = null,
            dueAt = null,
            project = null,
            priority = CoreTaskPriority.Normal,
            quiet = false,
            effectiveDirectionId = null,
        )

        val merged = wire.mergeInto(previous, "work")

        assertEquals("new title", merged.title)
        assertEquals("work", merged.manager)
        assertEquals("task", merged.itemType)
        assertNull(merged.doneAt)
        assertNull(merged.doneBy)
        assertNull(merged.doneReason)
        assertNull(merged.cancelledReason)
        assertNull(merged.dueAt)
        assertNull(merged.project)
        assertNull(merged.priority)
        assertNull(merged.effectiveDirectionId)
        assertEquals("dir-old", merged.directionId)
        assertEquals(previous.agents, merged.agents)
        assertSame(previous.ask, merged.ask)
        assertEquals(17, merged.view?.rank)
        assertEquals("ask-1", merged.view?.asks?.single()?.id)
        assertEquals(listOf("t0"), merged.after)
    }

    @Test fun summaryAskPendingFalseClearsOnlyTheOpenAsk() {
        val previous = richRow()
        val merged = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.Working, askPending = false)
            .mergeInto(previous, null)

        assertNull(merged.ask)
        assertNull(merged.view?.asks)
        assertEquals(TodoListSection.Working, merged.view?.section)
    }

    @Test fun needsWireDecodesKindAndSince() {
        val wire = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"t1","phase":"needs_you","ask_pending":true,"needs":{"kind":"decision","since":"2026-12-26T07:35:22Z"}}"""),
        )

        assertEquals("decision", wire.needs?.kind)
        assertEquals("2026-12-26T07:35:22Z", wire.needs?.since)
    }

    private fun waitingDetail(
        askedAt: String,
        phase: TodoPhase = TodoPhase.NeedsYou,
    ) = Todo(
        id = "t1",
        updatedAt = "2026-12-26T01:00:00Z",
        ask = TodoAsk(askedAt = askedAt, verdict = "needs_user"),
        view = TodoSummary(
            phase = phase,
            section = if (phase == TodoPhase.NeedsYou) TodoListSection.NeedsYou else TodoListSection.Working,
            since = askedAt,
            asks = listOf(OwnerAsk(id = "ask-1", kind = "decision", home = "todo")),
        ),
    )

    private fun waitingWire(
        since: String,
        phase: CoreTaskPhase = CoreTaskPhase.NeedsYou,
        askPending: Boolean? = true,
    ) = CoreTaskRowWire(
        id = "t1",
        phase = phase,
        updatedAt = "2026-12-26T01:00:00Z",
        askPending = askPending,
        needs = CoreTaskNeedsWire(kind = "decision", since = since),
    )

    @Test fun secondDecisionRoundRefetchesDetailWhenSinceAdvancesWithFrozenUpdatedAt() {
        val previous = waitingDetail("2026-12-26T07:35:22Z")
        val wire = waitingWire("2026-12-26T07:40:00Z")

        assertTrue(wire.needsBoundedDetail(previous, detailed = true))
    }

    @Test fun phaseAdvanceIntoWaitingRefetchesWithFrozenUpdatedAtEvenWithKnownAsk() {
        val previous = waitingDetail("2026-12-26T07:35:22Z", phase = TodoPhase.Working)
        val wire = waitingWire("2026-12-26T07:40:00Z")

        assertTrue(wire.needsBoundedDetail(previous, detailed = true))
    }

    @Test fun clearedAskPendingRefetchesStaleAskWithFrozenUpdatedAt() {
        val previous = waitingDetail("2026-12-26T07:35:22Z")
        val wire = waitingWire("2026-12-26T07:35:22Z", phase = CoreTaskPhase.Working, askPending = false)

        assertTrue(wire.needsBoundedDetail(previous, detailed = true))
    }

    @Test fun unchangedWaitingStateWithFrozenUpdatedAtKeepsDetailDedup() {
        val previous = waitingDetail("2026-12-26T07:35:22Z")
        val wire = waitingWire("2026-12-26T07:35:22Z")

        assertFalse(wire.needsBoundedDetail(previous, detailed = true))
    }

    @Test fun unchangedWaitingStateWithEquivalentTimestampFormatKeepsDetailDedup() {
        val previous = waitingDetail("2026-12-26T07:35:22.000Z")
        val wire = waitingWire("2026-12-26T07:35:22Z")

        assertFalse(wire.needsBoundedDetail(previous, detailed = true))
    }

    @Test fun firstPendingAskWithoutKnownAskStillRefetchesDetail() {
        val previous = Todo(
            id = "t1",
            updatedAt = "2026-12-26T01:00:00Z",
            view = TodoSummary(phase = TodoPhase.Working, section = TodoListSection.Working),
        )
        val wire = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = "2026-12-26T01:00:00Z",
            askPending = true,
            needs = CoreTaskNeedsWire(kind = "decision", since = "2026-12-26T07:35:22Z"),
        )

        assertTrue(wire.needsBoundedDetail(previous))
    }

    @Test fun freshnessWireDecodesCurrentAndRecheck() {
        val recheck = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw(
                """{"id":"t1","phase":"needs_you","ask_pending":true,"freshness":"recheck","needs":{"kind":"decision","since":"2026-12-26T07:35:22Z"}}""",
            ),
        )
        assertEquals("recheck", recheck.freshness)
        assertEquals("decision", recheck.needs?.kind)

        val current = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"t1","phase":"needs_you","freshness":"current"}"""),
        )
        assertEquals("current", current.freshness)
    }

    private val decisionUpdatedAt = "2026-12-26T01:00:00Z"
    private val decisionSince = "2026-12-26T07:35:22Z"
    private val decisionNow = Instant.parse("2026-12-26T08:00:00Z").toEpochMilli()

    private fun decisionTodo(
        id: String = "t1",
        freshness: String? = "current",
        askPending: Boolean? = true,
        needs: CoreTaskNeeds? = CoreTaskNeeds(CoreTaskNeedsKind.Decision, decisionSince),
    ) = Todo(
        id = id,
        title = "Decision",
        origin = "main",
        directionId = "main",
        effectiveDirectionId = "main",
        createdAt = decisionUpdatedAt,
        updatedAt = decisionUpdatedAt,
        phase = CoreTaskPhase.NeedsYou,
        freshness = freshness,
        askPending = askPending,
        needs = needs,
        ask = TodoAsk(outcome = "decide", verdict = "Choose", askedAt = decisionSince, question = "Continue?"),
        supervision = Supervision(supervisor = "main", state = "needs_user"),
        view = TodoSummary(
            phase = TodoPhase.NeedsYou,
            section = TodoListSection.NeedsYou,
            reason = TodoReason.OwnerDecides,
            since = decisionSince,
            rank = 0,
            asks = listOf(OwnerAsk(id = "ask-1", kind = "decision", home = "todo")),
        ),
    )

    @Test fun mergeIntoCarriesFreshnessNeedsAskPendingAndPhase() {
        val narrow = CoreTaskRowWire(
            id = "t_narrow",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            askPending = true,
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "decision", since = decisionSince),
            origin = "main",
            effectiveDirectionId = "main",
        ).mergeInto(null, "assistant")
        assertEquals("recheck", narrow.freshness)
        assertEquals(true, narrow.askPending)
        assertEquals(CoreTaskPhase.NeedsYou, narrow.phase)
        assertEquals(CoreTaskNeeds(CoreTaskNeedsKind.Decision, decisionSince), narrow.needs)
        assertTrue(narrow.view?.reason is TodoReason.Unknown)

        val previous = decisionTodo()
        val detailed = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            askPending = true,
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "decision", since = decisionSince),
        ).mergeInto(previous, "assistant")
        assertEquals("recheck", detailed.freshness)
        assertEquals(true, detailed.askPending)
        assertEquals(CoreTaskPhase.NeedsYou, detailed.phase)
        assertEquals(CoreTaskNeeds(CoreTaskNeedsKind.Decision, decisionSince), detailed.needs)
        assertEquals(TodoReason.OwnerDecides, detailed.view?.reason)
        assertSame(previous.ask, detailed.ask)
        assertSame(previous.supervision, detailed.supervision)

        // An older hub's omitted freshness keeps the known group; other phases and cleared asks clear needs.
        val omitted = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.NeedsYou).mergeInto(detailed, null)
        assertEquals("recheck", omitted.freshness)
        assertEquals(true, omitted.askPending)
        assertEquals(detailed.needs, omitted.needs)

        val working = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.Working).mergeInto(detailed, null)
        assertEquals(CoreTaskPhase.Working, working.phase)
        assertNull(working.freshness)
        assertNull(working.needs)

        val clearedSummary = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.NeedsYou, askPending = false)
            .mergeInto(detailed, null)
        assertEquals(false, clearedSummary.askPending)
        assertNull(clearedSummary.freshness)
        assertNull(clearedSummary.ask)
        assertNull(clearedSummary.needs)

        val cleared = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            askPending = false,
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "decision"),
        ).mergeInto(detailed, null)
        assertEquals("recheck", cleared.freshness)
        assertEquals(false, cleared.askPending)
        assertNull(cleared.ask)
        assertNull(cleared.needs)
    }

    @Test fun omittedFreshnessClearsOutsideActiveNeedsYou() {
        val previous = decisionTodo(freshness = "recheck")

        val active = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.NeedsYou).mergeInto(previous, null)
        assertEquals("recheck", active.freshness)

        val notNeedsYou = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.Working).mergeInto(previous, null)
        assertNull(notNeedsYou.freshness)

        val clearedAsk = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.NeedsYou, askPending = false)
            .mergeInto(previous, null)
        assertNull(clearedAsk.freshness)

        val explicit = CoreTaskRowWire(id = "t1", phase = CoreTaskPhase.NeedsYou, freshness = "current")
            .mergeInto(previous, null)
        assertEquals("current", explicit.freshness)
    }

    @Test fun agedDecisionFreshnessRecheckRefreshesDetailAndSuppressesCounting() {
        val previous = decisionTodo()
        val wire = CoreTaskRowWire(
            id = "t1",
            phase = CoreTaskPhase.NeedsYou,
            updatedAt = decisionUpdatedAt,
            askPending = true,
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "decision", since = decisionSince),
        )

        assertTrue(wire.needsBoundedDetail(previous, detailed = true))
        val merged = wire.mergeInto(previous, "assistant")
        assertEquals("recheck", merged.freshness)
        assertTrue(merged.recheckDecision())
        val entries = assistantEntries("main", "main", listOf(merged), emptyList(), emptyList(), emptyList(), emptyList(), decisionNow)
        assertTrue(entries.needsYou.none { it.key == "task:t1" })
        assertEquals(0, trayNeedsYou("main", entries, emptyList(), emptyList(), groupByOrigin = false).count)

        // Recovery to current refreshes again and restores counting.
        val recoveredWire = wire.copy(freshness = "current")
        assertTrue(recoveredWire.needsBoundedDetail(merged, detailed = true))
        val recovered = recoveredWire.mergeInto(merged, "assistant")
        assertEquals("current", recovered.freshness)
        assertFalse(recovered.recheckDecision())
        val recoveredEntries = assistantEntries(
            "main", "main", listOf(recovered), emptyList(), emptyList(), emptyList(), emptyList(), decisionNow,
        )
        assertEquals(1, trayNeedsYou("main", recoveredEntries, emptyList(), emptyList(), groupByOrigin = false).count)
    }

    @Test fun narrowSummaryFreshnessRecheckUsesNeedsFallback() {
        val decision = CoreTaskRowWire(
            id = "t_narrow_decision",
            phase = CoreTaskPhase.NeedsYou,
            origin = "main",
            effectiveDirectionId = "main",
            askPending = true,
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "decision", since = decisionSince),
        ).mergeInto(null, "assistant")
        assertTrue(decision.view?.reason is TodoReason.Unknown)
        assertEquals(CoreTaskNeedsKind.Decision, decision.needs?.kind)
        assertTrue(decision.recheckDecision())
        val entries = assistantEntries(
            "main", "main", listOf(decision), emptyList(), emptyList(), emptyList(), emptyList(), decisionNow,
        )
        assertTrue(entries.needsYou.none { it.key == "task:t_narrow_decision" })
        assertEquals(0, trayNeedsYou("main", entries, emptyList(), emptyList(), groupByOrigin = false).count)

        val nonDecision = CoreTaskRowWire(
            id = "t_narrow_retry",
            phase = CoreTaskPhase.NeedsYou,
            origin = "main",
            effectiveDirectionId = "main",
            freshness = "recheck",
            needs = CoreTaskNeedsWire(kind = "failed_start", since = decisionSince),
        ).mergeInto(null, "assistant")
        assertEquals(CoreTaskNeedsKind.Unknown("failed_start"), nonDecision.needs?.kind)
        assertFalse(nonDecision.recheckDecision())
    }

    @Test fun pendingReviewIsJustFinishedAndSomedaySurvivesASummaryRefresh() {
        val review = CoreTaskRowWire(id = "review", phase = CoreTaskPhase.PendingReview)
            .mergeInto(null, null)
        assertEquals(TodoPhase.Ready, review.view?.phase)
        assertEquals(TodoListSection.JustFinished, review.view?.section)

        val somedayPrevious = Todo(
            id = "later",
            somedayUntil = "2026-12-30T00:00:00Z",
            view = TodoSummary(phase = TodoPhase.Todo, section = TodoListSection.Todo),
        )
        val someday = CoreTaskRowWire(id = "later", phase = CoreTaskPhase.Idle)
            .mergeInto(somedayPrevious, null)
        assertEquals(TodoListSection.Someday, someday.view?.section)
    }

    @Test fun unknownCorePhaseAndPriorityRemainVisible() {
        val wire = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"future","phase":"future_phase","priority":"urgent"}"""),
        )

        val merged = wire.mergeInto(null, null)

        assertEquals(TodoPhase.Unknown("future_phase"), merged.view?.phase)
        assertEquals("urgent", merged.priority)
    }

    @Test fun writeReceiptPreservesRichStateAndClearsAuthoritativeScalars() {
        val previous = richRow()
        val receipt = raw("""{"id":"t1","title":"written","notes":"written notes","quiet":false}""")

        val merged = mergeTodoWrite(previous, receipt, "t1", "work")

        assertEquals("written", merged.title)
        assertEquals("written notes", merged.notes)
        assertEquals("work", merged.manager)
        assertEquals(previous.agents, merged.agents)
        assertEquals(previous.ask, merged.ask)
        assertEquals(17, merged.view?.rank)
        assertEquals("ask-1", merged.view?.asks?.single()?.id)
        assertNull(merged.doneAt)
        assertNull(merged.doneBy)
        assertNull(merged.doneReason)
        assertNull(merged.cancelledReason)
        assertNull(merged.cancelledAt)
        assertNull(merged.dueAt)
        assertNull(merged.project)
        assertNull(merged.priority)
    }

    @Test fun detailFoldKeepsUnsentViewAndDirectionState() {
        val previous = richRow()
        val detail = raw("""{
            "id":"t1","title":"detail","notes":"detail notes","phase":"working",
            "updated_at":"2026-12-22T00:00:00Z"
        }""")

        val merged = requireNotNull(mergeCoreTaskDetail(previous, detail, "work"))

        assertEquals("detail notes", merged.notes)
        assertEquals(17, merged.view?.rank)
        assertEquals("ask-1", merged.view?.asks?.single()?.id)
        assertEquals("dir-old", merged.directionId)
        assertEquals("dir-effective-old", merged.effectiveDirectionId)
        assertEquals("2026-12-30T00:00:00Z", merged.somedayUntil)
        assertEquals(listOf("t0"), merged.after)
    }

    @Test fun narrowSummaryMapsOriginSupervisorAndPipelineAttribution() {
        val payload = raw(
            """
            {
              "id": "t_narrow", "manager": "assistant", "title": "Fix the export button", "phase": "working",
              "updated_at": "2026-12-23T08:00:00Z", "effective_direction_id": "dir-eff",
              "origin": "conv-explore", "supervisor": "conv-sup", "working": {"reason": "running"},
              "role_pipeline": {
                "state": "running", "effective_state": "running", "revision": 5, "current": 0, "total": 2,
                "rework_rounds": 0, "max_rework_rounds": 2,
                "stages": [
                  {"id": "s1", "kind": "implement", "role": "dev", "current": true},
                  {"id": "s2", "kind": "review", "role": "reviewer"}
                ],
                "updated_at": "2026-12-23T08:00:00Z", "visible_in_dock": true,
                "attention_state": "auto_processing", "owner_action_required": false,
                "handler": {"kind": "stage_agent", "role": "dev", "retry_count": 1, "max_retries": 2},
                "human_reason": "Stage 1 (dev) is working on the task.",
                "suggested_actions": ["nudge_receipt", "retry_stage"],
                "technical_detail": "state=running stage=1/2"
              }
            }
            """.trimIndent(),
        )
        val wire = JsonCodec.decodeFromJsonElement(CoreTaskRowWire.serializer(), payload)
        val item = wire.mergeInto(null, "assistant")
        assertEquals("conv-explore", item.origin)
        assertEquals("dir-eff", item.effectiveDirectionId)
        assertEquals("conv-sup", item.supervision?.supervisor)
        assertEquals(RolePipelineEffectiveState.Running, item.rolePipeline?.effectiveState)
        assertEquals(true, item.rolePipeline?.visibleInDock)
        assertEquals(RolePipelineAttentionState.AutoProcessing, item.rolePipeline?.attentionState)
        assertEquals(false, item.rolePipeline?.ownerActionRequired)
        assertEquals(1, item.rolePipeline?.handler?.retryCount)
        assertEquals("Stage 1 (dev) is working on the task.", item.rolePipeline?.humanReason)
        assertEquals(listOf("nudge_receipt", "retry_stage"), item.rolePipeline?.suggestedActions?.map { it.raw })
        assertEquals("state=running stage=1/2", item.rolePipeline?.technicalDetail)

        // Older Hub without origin/supervisor keeps the resolved direction as the legacy home.
        val old = CoreTaskRowWire(
            id = "t_old", phase = CoreTaskPhase.Working, updatedAt = "2026-12-23T08:00:00Z",
            effectiveDirectionId = "dir-legacy",
        ).mergeInto(null, "assistant")
        assertEquals("dir-legacy", old.origin)
        assertEquals("dir-legacy", old.effectiveDirectionId)
        assertNull(old.supervision)

        // A pending_review row without a detail read keeps the conservative user_check classification floor.
        val review = CoreTaskRowWire(
            id = "t_review", phase = CoreTaskPhase.PendingReview, supervisor = "conv-sup",
        ).mergeInto(null, "assistant")
        assertEquals("conv-sup", review.supervision?.supervisor)
        assertEquals("user_check", review.supervision?.state)

        // A working reviewing row reads as the supervisor's pending review.
        val reviewing = CoreTaskRowWire(
            id = "t_reviewing", phase = CoreTaskPhase.Working, supervisor = "conv-sup",
            working = persona.core.contracts.generated.CoreTaskWorking(persona.core.contracts.generated.CoreTaskWorkingReason.Reviewing),
        ).mergeInto(null, "assistant")
        assertEquals("conv-sup", reviewing.supervision?.supervisor)
        assertEquals("pending_review", reviewing.supervision?.state)

        // A working row with an ordinary supervisor keeps the supervisor without forging a review state.
        val working = CoreTaskRowWire(
            id = "t_working", phase = CoreTaskPhase.Working, supervisor = "conv-sup",
            working = persona.core.contracts.generated.CoreTaskWorking(persona.core.contracts.generated.CoreTaskWorkingReason.Running),
        ).mergeInto(null, "assistant")
        assertEquals("conv-sup", working.supervision?.supervisor)
        assertEquals("", working.supervision?.state)
    }

    @Test fun mergedCountsCoverBothDomainsQuietCanWaitSomedayAndCarriedSteps() {
        val rows = listOf(
            Todo(id = "parent", view = view(TodoListSection.Working)),
            Todo(id = "child", partOf = "parent", view = view(TodoListSection.Todo)),
            Todo(id = "needs", view = view(TodoListSection.NeedsYou)),
            Todo(id = "quiet-needs", quiet = true, view = view(TodoListSection.NeedsYou)),
            Todo(id = "can-wait", view = view(TodoListSection.CanWait)),
            Todo(
                id = "someday",
                somedayUntil = "2026-12-30T00:00:00Z",
                view = view(TodoListSection.Todo),
            ),
            Todo(id = "working", view = view(TodoListSection.Working)),
            Todo(id = "waiting", view = view(TodoListSection.Waiting)),
            Todo(
                id = "just-finished",
                doneAt = "2026-12-21T00:00:00Z",
                view = view(TodoListSection.JustFinished, TodoPhase.Ready),
            ),
            Todo(
                id = "cancelled",
                cancelledAt = "2026-12-21T00:00:00Z",
                view = view(TodoListSection.Done, TodoPhase.Done),
            ),
            Todo(id = "todo", view = view(TodoListSection.Todo)),
        )

        val counts = rows.dualDomainCounts()

        assertEquals(7, counts.open)
        assertEquals(1, counts.needsYou)
        assertEquals(3, counts.inProgress)
        assertEquals(2, counts.sections.needsYou)
        assertEquals(1, counts.sections.canWait)
        assertEquals(2, counts.sections.working)
        assertEquals(1, counts.sections.waiting)
        assertEquals(1, counts.sections.todo)
        assertEquals(1, counts.sections.someday)
        assertEquals(1, counts.sections.justFinished)
        assertEquals(1, counts.sections.done)
    }

    @Test fun dueMergeAddsCountsDeduplicatesIdsAndKeepsEarliestBoundary() {
        val overdue = TodoBoardDueKey.of("overdue")
        val first = TodoBoardDue(
            groups = listOf(TodoBoardDueGroup(overdue, 2, 2, ids("a", "shared"))),
            nextBoundary = "2026-12-23T00:00:00Z",
            zone = "Asia/Tokyo",
        )
        val second = TodoBoardDue(
            groups = listOf(TodoBoardDueGroup(overdue, 1, 1, ids("shared", "b"))),
            nextBoundary = "2026-12-22T00:00:00Z",
            zone = "UTC",
        )

        val merged = requireNotNull(mergeTodoDue(first, second))

        assertEquals(3, merged.groups.single().totalCount)
        assertEquals(3, merged.groups.single().visibleCount)
        assertEquals(ids("a", "shared", "b"), merged.groups.single().todoIds)
        assertEquals("2026-12-22T00:00:00Z", merged.nextBoundary)
        assertEquals("Asia/Tokyo", merged.zone)
    }

    @Test fun personalScheduleOnlyRowsAreSkipped() {
        val item = raw("""{"id":"p1","title":"Schedule","schedule_only":true}""")
        assertNull(personalTodoFromJson(item, null))

        val normal = personalTodoFromJson(raw("""{"id":"p2","title":"Milk"}"""), "work")
        assertEquals("work", normal?.manager)
        assertEquals("personal", normal?.itemType)
        assertTrue(normal?.view?.section == TodoListSection.Todo)
    }

    @Test fun staleFailedStartClearedWhenTaskRestartsClosesCancelsOrIsSuperseded() {
        val failedAt = "2026-12-29T08:00:00Z"
        val doneAt = "2026-12-29T10:00:00Z"
        val cachedFailed = Todo(
            id = "t_prod",
            title = "Deploy release",
            origin = "main",
            doneAt = failedAt,
            updatedAt = failedAt,
            startError = "Codex paused on Hooks need review",
            failedStartSuperseded = false,
            phase = CoreTaskPhase.NeedsYou,
            needs = CoreTaskNeeds(kind = CoreTaskNeedsKind.Retry, since = failedAt),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.FailedStart,
                line = TodoLine(key = TodoLineKey.FailedStart.raw),
                asks = listOf(OwnerAsk(id = "todo:retry@$failedAt", kind = "retry", home = "todo")),
            ),
        )

        // 1. Summary refresh after task succeeded and was accepted (`phase: "done"`, `done_reason: "accepted"`).
        val doneSummary = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"t_prod","title":"Deploy release","phase":"done","done_at":"$doneAt","updated_at":"$doneAt","done_by":"review","done_reason":"accepted"}"""),
        )
        val mergedDone = doneSummary.mergeInto(cachedFailed, "assistant")
        assertNull(mergedDone.startError)
        assertNull(mergedDone.failedStartSuperseded)
        assertEquals(CoreTaskPhase.Done, mergedDone.phase)
        assertNull(mergedDone.needs)
        assertEquals("review", mergedDone.doneBy)
        assertEquals("accepted", mergedDone.doneReason)
        assertEquals(TodoPhase.Done, mergedDone.view?.phase)
        assertEquals(TodoReason.Completed, mergedDone.view?.reason)
        assertNull(mergedDone.view?.line)
        assertNull(mergedDone.view?.asks)

        // 2. Detail fetch after completion omits `start_error` and `failed_start_superseded` (omitempty/omitzero).
        val doneDetail = raw("""{"id":"t_prod","title":"Deploy release","phase":"done","done_at":"$doneAt","updated_at":"$doneAt","done_by":"review","done_reason":"accepted"}""")
        val mergedDetail = requireNotNull(mergeCoreTaskDetail(cachedFailed, doneDetail, "assistant"))
        assertNull(mergedDetail.startError)
        assertNull(mergedDetail.failedStartSuperseded)
        assertEquals(TodoReason.Completed, mergedDetail.view?.reason)
        assertNull(mergedDetail.view?.line)
        assertNull(mergedDetail.view?.asks)

        // 3. Summary refresh after task restarted and is working.
        val workingSummary = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.Working,
            updatedAt = "2026-12-29T08:10:00Z",
        )
        val mergedWorking = workingSummary.mergeInto(cachedFailed, "assistant")
        assertNull(mergedWorking.startError)
        assertNull(mergedWorking.failedStartSuperseded)
        assertEquals(CoreTaskPhase.Working, mergedWorking.phase)
        assertNull(mergedWorking.needs)
        assertEquals(TodoReason.Unknown(""), mergedWorking.view?.reason)
        assertNull(mergedWorking.view?.line)
        assertNull(mergedWorking.view?.asks)

        // 4. Summary refresh after cancellation or supersession by another completed task.
        val cancelledSummary = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.Cancelled,
            doneAt = doneAt,
            cancelledAt = doneAt,
            updatedAt = doneAt,
        )
        val mergedCancelled = cancelledSummary.mergeInto(cachedFailed, "assistant")
        assertNull(mergedCancelled.startError)
        assertNull(mergedCancelled.failedStartSuperseded)
        assertEquals(TodoReason.Canceled, mergedCancelled.view?.reason)
        assertNull(mergedCancelled.view?.asks)

        val supersededSummary = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.Done,
            doneAt = failedAt,
            updatedAt = doneAt,
            failedStartSuperseded = true,
        )
        val mergedSuperseded = supersededSummary.mergeInto(cachedFailed, "assistant")
        assertEquals(true, mergedSuperseded.failedStartSuperseded)
        assertEquals(TodoListSection.Done, mergedSuperseded.view?.section)
        assertEquals(TodoReason.Superseded, mergedSuperseded.view?.reason)
        assertNull(mergedSuperseded.view?.asks)

        // 5. Write receipt closing or reopening the failed-start row clears stale failure scalars.
        val closedWrite = mergeTodoWrite(cachedFailed, raw("""{"id":"t_prod","title":"Deploy release","done_at":"$doneAt"}"""), "t_prod", "assistant")
        assertNull(closedWrite.startError)
        assertNull(closedWrite.failedStartSuperseded)
        assertEquals(TodoPhase.Done, closedWrite.view?.phase)
        assertEquals(TodoReason.Completed, closedWrite.view?.reason)
        assertNull(closedWrite.view?.asks)

        val reopenedWrite = mergeTodoWrite(cachedFailed, raw("""{"id":"t_prod","title":"Deploy release"}"""), "t_prod", "assistant")
        assertNull(reopenedWrite.startError)
        assertNull(reopenedWrite.failedStartSuperseded)
        assertEquals(TodoReason.Unknown(""), reopenedWrite.view?.reason)
        assertNull(reopenedWrite.view?.asks)

        // 6. Idle refresh with a non-start_failed idle reason also clears stale failure scalars.
        val finishedIdle = CoreTaskRowWire(
            id = "t_prod",
            title = "Deploy release",
            phase = CoreTaskPhase.Idle,
            idle = CoreTaskIdle(reason = CoreTaskIdleReason.Finished),
            updatedAt = doneAt,
        ).mergeInto(cachedFailed, "assistant")
        assertNull(finishedIdle.startError)
        assertNull(finishedIdle.failedStartSuperseded)
        assertEquals(TodoReason.Unknown(""), finishedIdle.view?.reason)
    }

    @Test fun staleNeedsUserDecisionClearedAcrossAnswerWorkingAndUserCheckTransitions() {
        val createdAt = "2026-12-29T05:00:00Z"
        val askedAt = "2026-12-29T05:08:00Z"
        val userCheckAt = "2026-12-29T05:48:00Z"
        val checkNow = Instant.parse("2026-12-29T06:07:00Z").toEpochMilli()
        val cachedNeedsUser = Todo(
            id = "todo_48833",
            title = "Sync remote host config",
            origin = "conv_dir",
            directionId = "conv_dir",
            effectiveDirectionId = "conv_dir",
            createdAt = createdAt,
            updatedAt = createdAt,
            phase = CoreTaskPhase.NeedsYou,
            askPending = true,
            needs = CoreTaskNeeds(CoreTaskNeedsKind.Decision, askedAt),
            ask = TodoAsk(
                outcome = "decide",
                verdict = "Which remote alias should be used?",
                askedAt = askedAt,
                question = "Provide the target alias or continue with fallback.",
                options = listOf(
                    TodoDecisionOption(label = "Use fallback path", leadsTo = "Continue with fallback"),
                    TodoDecisionOption(label = "Provide host alias", leadsTo = "Use custom remote host"),
                ),
            ),
            supervision = Supervision(supervisor = "conv_dir", state = "needs_user"),
            decisionReview = DecisionReview(reviewAt = askedAt, dismissalId = "dism-1"),
            decisionLater = TodoDecisionLater(roundAt = askedAt, laterUntil = "2026-12-29T09:00:00Z", receipt = "later-1"),
            view = TodoSummary(
                phase = TodoPhase.NeedsYou,
                section = TodoListSection.NeedsYou,
                reason = TodoReason.OwnerDecides,
                since = askedAt,
                asks = listOf(
                    OwnerAsk(
                        id = "todo:decision@$askedAt",
                        kind = "decision",
                        home = "todo",
                        round = askedAt,
                    ),
                ),
            ),
        )

        // 1. Answered -> working summary omits ask_pending (server omitempty) and keeps updated_at frozen.
        val workingSummary = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"todo_48833","title":"Sync remote host config","phase":"working","updated_at":"$createdAt","supervisor":"conv_dir","effective_direction_id":"conv_dir"}"""),
        )
        assertTrue(workingSummary.needsBoundedDetail(cachedNeedsUser, detailed = true))
        val mergedWorking = workingSummary.mergeInto(cachedNeedsUser, "assistant")
        assertNull(mergedWorking.ask)
        assertEquals(false, mergedWorking.askPending)
        assertEquals("", mergedWorking.supervision?.state)
        assertEquals("conv_dir", mergedWorking.supervision?.supervisor)
        assertEquals(TodoReason.Unknown(""), mergedWorking.view?.reason)
        assertNull(mergedWorking.view?.asks)
        val workingEntries = assistantEntries(
            "conv_dir", "conv_main", listOf(mergedWorking), emptyList(), emptyList(), emptyList(), emptyList(), checkNow,
        )
        assertTrue(workingEntries.needsYou.none { it.key == "task:todo_48833" })

        // 2. Detail read after answer omits ask, ask_pending, decision_review, and decision_later: all must clear.
        val workingDetailRaw = raw(
            """{"id":"todo_48833","title":"Sync remote host config","notes":"sync","phase":"working","updated_at":"$createdAt","supervision":{"supervisor":"conv_dir","state":""}}""",
        )
        val mergedWorkingDetail = requireNotNull(mergeCoreTaskDetail(cachedNeedsUser, workingDetailRaw, "assistant"))
        assertNull(mergedWorkingDetail.ask)
        assertNull(mergedWorkingDetail.decisionReview)
        assertNull(mergedWorkingDetail.decisionLater)
        assertEquals(false, mergedWorkingDetail.askPending)
        assertEquals("", mergedWorkingDetail.supervision?.state)
        assertNull(mergedWorkingDetail.view?.asks)

        // 3. Direct summary transition needs_user -> pending_review (user_check) with ask_pending=true and frozen updated_at:
        //    must evict the stale outcome="decide" ask immediately and still request bounded detail for the new user_check ask.
        val userCheckSummary = JsonCodec.decodeFromJsonElement(
            CoreTaskRowWire.serializer(),
            raw("""{"id":"todo_48833","title":"Sync remote host config","phase":"pending_review","ask_pending":true,"updated_at":"$createdAt","supervisor":"conv_dir","effective_direction_id":"conv_dir"}"""),
        )
        assertTrue(userCheckSummary.needsBoundedDetail(cachedNeedsUser, detailed = true))
        val mergedUserCheckSummary = userCheckSummary.mergeInto(cachedNeedsUser, "assistant")
        assertNull(mergedUserCheckSummary.ask)
        assertEquals(true, mergedUserCheckSummary.askPending)
        assertEquals("user_check", mergedUserCheckSummary.supervision?.state)
        assertEquals(TodoPhase.Ready, mergedUserCheckSummary.view?.phase)
        assertEquals(TodoReason.Unknown(""), mergedUserCheckSummary.view?.reason)
        assertNull(mergedUserCheckSummary.view?.asks)
        // Because ask was evicted while ask_pending=true, a subsequent poll retries detail hydration automatically.
        assertTrue(userCheckSummary.needsBoundedDetail(mergedUserCheckSummary, detailed = true))

        // 4. Authoritative user_check detail installs the new verification ask and clears stale decision metadata;
        //    unchanged subsequent polls dedup cleanly.
        val userCheckDetailRaw = raw(
            """{"id":"todo_48833","title":"Sync remote host config","notes":"sync","phase":"pending_review","ask_pending":true,"updated_at":"$createdAt","supervision":{"supervisor":"conv_dir","state":"user_check"},"ask":{"verdict":"✅ 做完了：请验收结果","asked_at":"$userCheckAt","summary":"Fallback workspace verified"}}""",
        )
        val mergedUserCheckDetail = requireNotNull(mergeCoreTaskDetail(cachedNeedsUser, userCheckDetailRaw, "assistant"))
        assertEquals("✅ 做完了：请验收结果", mergedUserCheckDetail.ask?.verdict)
        assertNull(mergedUserCheckDetail.ask?.outcome)
        assertEquals(userCheckAt, mergedUserCheckDetail.ask?.askedAt)
        assertEquals("user_check", mergedUserCheckDetail.supervision?.state)
        assertNull(mergedUserCheckDetail.decisionReview)
        assertNull(mergedUserCheckDetail.decisionLater)
        assertFalse(mergedUserCheckDetail.isBlockedDecision)
        assertFalse(userCheckSummary.needsBoundedDetail(mergedUserCheckDetail, detailed = true))

        // 5. Blocked decision ask on both todo.ask and todo.view.asks is also cleared on PendingReview (user_check).
        val cachedBlocked = cachedNeedsUser.copy(
            ask = cachedNeedsUser.ask!!.copy(delivery = "blocked", chosen = "Use fallback path"),
            view = cachedNeedsUser.view!!.copy(
                asks = listOf(
                    OwnerAsk(
                        id = "todo:decision@$askedAt",
                        kind = "decision",
                        home = "todo",
                        round = askedAt,
                        delivery = "blocked",
                        chosen = "Use fallback path",
                    ),
                ),
            ),
        )
        assertTrue(cachedBlocked.isBlockedDecision)
        val blockedToUserCheck = userCheckSummary.mergeInto(cachedBlocked, "assistant")
        assertNull(blockedToUserCheck.ask)
        assertNull(blockedToUserCheck.view?.asks)
        assertFalse(blockedToUserCheck.isBlockedDecision)

        // 6. A newer needs_user decision round evicts the older round's ask on summary merge.
        val nextRoundSummary = CoreTaskRowWire(
            id = "todo_48833",
            title = "Sync remote host config",
            phase = CoreTaskPhase.NeedsYou,
            askPending = true,
            updatedAt = createdAt,
            needs = CoreTaskNeedsWire(kind = "decision", since = "2026-12-29T05:30:00Z"),
        )
        assertTrue(nextRoundSummary.needsBoundedDetail(cachedNeedsUser, detailed = true))
        val mergedNextRound = nextRoundSummary.mergeInto(cachedNeedsUser, "assistant")
        assertNull(mergedNextRound.ask)
        assertTrue(nextRoundSummary.needsBoundedDetail(mergedNextRound, detailed = true))
    }

    private fun view(
        section: TodoListSection,
        phase: TodoPhase = when (section) {
            TodoListSection.Done -> TodoPhase.Done
            TodoListSection.JustFinished -> TodoPhase.Ready
            TodoListSection.Someday -> TodoPhase.Someday
            else -> TodoPhase.Todo
        },
    ) = TodoSummary(phase = phase, section = section)

    private fun ids(vararg values: String) = values.map { TodoID(it) }
}
