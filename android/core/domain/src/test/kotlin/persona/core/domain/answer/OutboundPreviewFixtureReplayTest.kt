package persona.core.domain.answer

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.junit.runners.Parameterized
import persona.core.contracts.Interaction
import persona.core.contracts.MessagePreview
import persona.core.contracts.MessagePreviewReply
import persona.core.contracts.SenderOption
import persona.core.domain.OutboundPreviewFixtureReader
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.contentOrNull
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject

/**
 * Replays every shared U1 outbound-preview fixture case (`spec/fixtures/outbound-preview/u1/cases.json`) against
 * Android's canonical domain projection and gates (U1-V1 through U1-V7): no blind quick approval, full-body review
 * required before approval/direct send, canonical preview source, explicit truncation gates, dual-digest edit/hash
 * binding, degraded-preview re-projection with a review floor across outward channels, and complete everyone-mention
 * labels (including CJK labels, ellipsis labels and raw body tags). Every case is read dynamically from the fixture
 * document; no scenario count or name is hardcoded.
 */
@RunWith(Parameterized::class)
class OutboundPreviewFixtureReplayTest(
    private val caseName: String,
    private val fixture: OutboundPreviewFixtureReader.Case,
) {
    @Test
    fun replaysCaseAgainstAndroidDomainContract() {
        val root = fixture.value
        val initial = root.getValue("initial").jsonObject
        val expected = root.getValue("expected").jsonObject
        val events = root.getValue("events").jsonArray.map { it.jsonObject }

        val initialInteraction = interactionOf(initial, caseName)
        val channel = initial.str("channel")!!
        val bodyRunes = initial.integer("body_runes")!!
        val bodyLines = initial.integer("body_lines")!!
        val foldLines = initial.integer("fold_lines")!!
        val editable = initial.str("editable_text")
        val bodyText = initial.str("body_text")
        val hasEditableText = !editable.isNullOrBlank()
        val senderOptions = senderOptionsOf(initial)
        val defaultSender = initial.str("default_sender")
        val mentions = stringsOf(initial["mentions"])
        val revision = initial.str("revision")!!
        val outboundUserConfirm = initial.str("outbound_user_confirm")
        val autonomous = initial.boolean("autonomous") == true
        val entry = initial.str("entry")!!

        val canonicalText: String = when {
            hasEditableText -> editable
            !bodyText.isNullOrEmpty() -> bodyText
            else -> "body:$channel:$bodyRunes"
        }
        var currentInteraction = initialInteraction
        var previewState = initial.str("preview_state")!!
        var truncationReason = initial["truncation"]?.takeIf { it !is JsonNull }?.jsonObject?.str("reason")
        var originalRunes = initial["truncation"]?.takeIf { it !is JsonNull }?.jsonObject?.integer("original_runes")

        // Initial projection must agree with the initial fixture state before any event is replayed.
        val initialSummary = initialInteraction.outboundPreviewSummary()
        assertEquals("$caseName initial preview_state", previewState, initialSummary.previewState.name.lowercase())
        assertEquals(
            "$caseName initial preview_source",
            previewSourceName(previewState, hasEditableText),
            initialSummary.previewSource.name.lowercase(),
        )
        assertEquals(
            "$caseName initial requires_review",
            initial.boolean("requires_review"),
            initialSummary.requiresReview,
        )

        // Every fixture card is outward: Android must not offer one-tap Allow, and quick entries must refuse it.
        assertTrue("$caseName isOutboundCard", initialInteraction.isOutboundCard)
        assertTrue("$caseName requiresFullPreviewReview", initialInteraction.requiresFullPreviewReview)
        assertEquals(
            "$caseName blocksQuickAllow",
            expected.boolean("quick_allow_offered") == false,
            initialInteraction.blocksQuickAllow,
        )
        for (quickEntry in listOf(
            AnswerEntry.Notification, AnswerEntry.LockScreen, AnswerEntry.Watch, AnswerEntry.SiriShortcut,
        )) {
            val quickAllow = AnswerBuilder.build(
                initialInteraction, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = quickEntry),
            )
            assertFalse("$caseName quick Allow must be refused on $quickEntry", quickAllow.allowed)
            val quickAlways = AnswerBuilder.build(
                initialInteraction, AnswerAction.Always, AnswerDraft(), AnswerContext(entry = quickEntry),
            )
            assertFalse("$caseName quick Always must be refused on $quickEntry", quickAlways.allowed)
        }

        // ---- Replay the fixture events through the same contract state machine. ----
        var shownFullBody = false
        var expanded = false
        var confirmedFullBody = false
        var editedText: String? = null
        var approval = OutboundApprovalSubmission(
            cardRevision = revision,
            canonicalText = canonicalText,
            displayedText = canonicalText,
        )
        var decision = "none"
        var decisionEntry = "none"
        var sendMode = "none"
        var decisionsRecorded = 0
        var appliedBody: String? = null
        var appliedTextSource = "none"
        var appliedRevision: String? = null
        var hashBound: Boolean? = null
        val refusals = mutableListOf<Pair<String, String>>()

        fun displayedText(): String = approval.displayedText ?: canonicalText
        fun previewSourceName(): String = previewSourceName(previewState, hasEditableText)
        fun folded(): Boolean = bodyLines > foldLines
        fun truncationNotice(): Boolean {
            if (previewState != "truncated") return false
            val reason = truncationReason
            val original = originalRunes
            return reason in OutboundTruncationReasons && original != null && original > 0
        }
        fun senderAutonomousOk(): Boolean {
            if (senderOptions.isEmpty()) return true
            val key = defaultSender?.takeIf(String::isNotBlank) ?: return false
            val matches = senderOptions.filter { it.key == key }
            if (matches.size != 1) return false
            val option = matches.single()
            return !option.disabled && option.identity == "bot"
        }
        fun mentionsEveryone(): Boolean = currentInteraction.outboundMentionsEveryone(displayedText())
        fun quickBlockReasons(shown: Boolean): List<String> {
            val reasons = currentInteraction.outboundQuickAllowBlockReasons(shown).toMutableList()
            // The fixture folds by declared line counts; Android's projection sees a single-line placeholder body.
            if (folded() && !shown && "body_folded" !in reasons) {
                val at = reasons.indexOf("summary_only").let { if (it >= 0) it + 1 else 0 }
                reasons.add(at, "body_folded")
            }
            return reasons
        }
        fun directBodyReasons(): List<String> {
            val reasons = mutableListOf<String>()
            if (previewState == "absent") reasons += "preview_absent"
            else if (previewState == "truncated") reasons += "preview_truncated"
            if (previewSourceName() != "canonical") reasons += "summary_only"
            return reasons
        }
        fun directBlockReasons(): List<String> {
            val reasons = directBodyReasons().toMutableList()
            if (senderOptions.isNotEmpty()) reasons += "sender_options"
            if (!(shownFullBody || confirmedFullBody)) reasons += "full_body_unseen"
            return reasons
        }
        fun noCardBlockReasons(): List<String> {
            val reasons = mutableListOf<String>()
            if (outboundUserConfirm != "off") reasons += "user_confirm_on"
            reasons += directBodyReasons()
            if (!shownFullBody) reasons += "full_body_unseen"
            if (!senderAutonomousOk()) reasons += "sender_autonomous_blocked"
            if (mentionsEveryone()) reasons += "mentions_everyone"
            return reasons
        }
        fun autonomousBlockReasons(): List<String> {
            val reasons = mutableListOf<String>()
            if (!autonomous) reasons += "not_autonomous"
            reasons += directBodyReasons()
            if (!shownFullBody) reasons += "full_body_unseen"
            if (!senderAutonomousOk()) reasons += "sender_autonomous_blocked"
            if (mentionsEveryone()) reasons += "mentions_everyone"
            return reasons
        }
        fun decide(action: String, entryOverride: String? = null, mode: String = "card") {
            if (decision != "none" || decisionsRecorded != 0) {
                refusals += action to "already_decided"
                return
            }
            val reasons: List<String> = when (action) {
                "approve" -> {
                    if (entry !in setOf("card", "open")) {
                        refusals += action to "wrong_entry"
                        return
                    }
                    if (!shownFullBody) {
                        refusals += action to "full_body_unseen"
                        return
                    }
                    approval.refusalReasons
                }
                "quick_allow" -> {
                    val blocked = quickBlockReasons(shownFullBody)
                    if (blocked.isNotEmpty()) {
                        refusals += action to blocked.first()
                        return
                    }
                    if (entry != "quick") {
                        refusals += action to "wrong_entry"
                        return
                    }
                    approval.refusalReasons
                }
                "direct_send" -> {
                    if (entry != "direct") {
                        refusals += action to "wrong_entry"
                        return
                    }
                    val blocked = directBlockReasons()
                    if (blocked.isNotEmpty()) {
                        refusals += action to blocked.first()
                        return
                    }
                    approval.refusalReasons
                }
                "no_card_send" -> {
                    val blocked = noCardBlockReasons()
                    if (blocked.isNotEmpty()) {
                        refusals += action to blocked.first()
                        return
                    }
                    approval.refusalReasons
                }
                "autonomous_approve" -> {
                    val blocked = autonomousBlockReasons()
                    if (blocked.isNotEmpty()) {
                        refusals += action to blocked.first()
                        return
                    }
                    approval.refusalReasons
                }
                else -> error("Unsupported decision action $action in $caseName")
            }
            if (reasons.isNotEmpty()) {
                refusals += action to reasons.first()
                return
            }
            decision = "approve"
            decisionEntry = entryOverride ?: entry
            sendMode = mode
            decisionsRecorded = 1
            appliedBody = displayedText()
            appliedTextSource = if (editedText != null) "edited" else "original"
            appliedRevision = approval.submittedRevision
            hashBound = approval.hashBound
        }

        for (event in events) {
            when (val kind = event.str("type")) {
                "view" -> {
                    if (previewState == "absent" && !currentInteraction.hasNonBlankEditableText) {
                        refusals += kind to "preview_absent"
                    } else {
                        shownFullBody = true
                    }
                }
                "expand" -> {
                    if (expanded) refusals += kind to "already_expanded"
                    else if (previewState == "absent" && !currentInteraction.hasNonBlankEditableText) {
                        refusals += kind to "preview_absent"
                    } else {
                        expanded = true
                        shownFullBody = true
                    }
                }
                "confirm_full_body" -> {
                    when {
                        previewState == "absent" -> refusals += kind to "preview_absent"
                        previewState == "truncated" -> refusals += kind to "preview_truncated"
                        previewSourceName() != "canonical" -> refusals += kind to "summary_only"
                        else -> confirmedFullBody = true
                    }
                }
                "edit" -> {
                    val text = event.str("text")
                    when {
                        decision != "none" -> refusals += kind to "already_decided"
                        !currentInteraction.hasNonBlankEditableText -> refusals += kind to "not_editable"
                        text.isNullOrBlank() -> refusals += kind to "empty_text"
                        else -> {
                            editedText = text
                            approval = approval.afterEdit(text)
                        }
                    }
                }
                "submit" -> {
                    if (decision != "none") {
                        refusals += kind to "already_decided"
                    } else {
                        val edited = event.str("edited_text")
                        approval = approval.submit(
                            revision = event.str("revision"),
                            submittedText = edited ?: displayedText(),
                            draftDigest = event.str("draft_sha256"),
                            approvedDigest = event.str("approved_text_sha256"),
                        )
                    }
                }
                "approve" -> decide("approve")
                "quick_allow" -> decide("quick_allow", entryOverride = "quick")
                "direct_send" -> decide("direct_send")
                "no_card_send" -> decide("no_card_send", entryOverride = "direct", mode = "no_card")
                "autonomous_approve" -> decide("autonomous_approve", entryOverride = "open", mode = "autonomous")
                "deny" -> {
                    if (decision != "none" || decisionsRecorded != 0) refusals += kind to "already_decided"
                    else {
                        decision = "deny"
                        decisionEntry = entry
                        sendMode = "card"
                        decisionsRecorded = 1
                    }
                }
                "truncate_preview" -> {
                    val reason = event.str("reason")
                    if (reason !in OutboundTruncationReasons) refusals += kind to "invalid_reason"
                    else if (bodyRunes < 1) refusals += kind to "empty_body"
                    else {
                        previewState = "truncated"
                        truncationReason = reason
                        originalRunes = bodyRunes
                        shownFullBody = false
                        expanded = false
                        confirmedFullBody = false
                        val preview = currentInteraction.messagePreview
                        if (preview != null) {
                            currentInteraction = currentInteraction.copy(
                                messagePreview = preview.copy(
                                    truncated = true,
                                    truncationReason = reason,
                                    originalRunes = bodyRunes,
                                ),
                            )
                        }
                    }
                }
                "degrade_preview" -> {
                    previewState = "absent"
                    truncationReason = null
                    originalRunes = null
                    shownFullBody = false
                    expanded = false
                    confirmedFullBody = false
                    currentInteraction = currentInteraction.degradeOutboundPreview()
                    // Re-project from the degraded interaction state through production projection.
                    val degraded = currentInteraction.outboundPreviewSummary()
                    assertEquals(
                        "$caseName degraded preview_state",
                        previewState,
                        degraded.previewState.name.lowercase(),
                    )
                    assertEquals(
                        "$caseName degraded preview_source",
                        previewSourceName(),
                        degraded.previewSource.name.lowercase(),
                    )
                    assertEquals(
                        "$caseName degraded requires_review",
                        currentInteraction.requiresReview,
                        degraded.requiresReview,
                    )
                    assertFalse("$caseName degraded body unavailable", degraded.bodyAvailable)
                    if (degraded.isOutbound && !currentInteraction.hasNonBlankEditableText) {
                        assertTrue("$caseName degraded outward review floor", degraded.requiresReview)
                    }
                }
                else -> error("Unsupported fixture event $kind in $caseName")
            }
        }

        // ---- Final expected contract fields projected from the final interaction state. ----
        val summary = currentInteraction.outboundPreviewSummary()
        assertEquals("$caseName preview_state", expected.str("preview_state"), previewState)
        assertEquals("$caseName preview_source", expected.str("preview_source"), summary.previewSource.name.lowercase())
        assertEquals("$caseName preview_state summary", expected.str("preview_state"), summary.previewState.name.lowercase())
        assertEquals("$caseName truncation_notice", expected.boolean("truncation_notice"), summary.hasExplicitTruncationNotice)
        assertEquals("$caseName requires_review", expected.boolean("requires_review"), summary.requiresReview)
        assertEquals("$caseName target_visible", expected.boolean("target_visible"), summary.targetVisible)
        assertEquals("$caseName sender_visible", expected.boolean("sender_visible"), summary.senderVisible)
        assertEquals("$caseName mentions_visible", expected.boolean("mentions_visible"), summary.mentionsVisible)
        assertEquals("$caseName attachments_visible", expected.boolean("attachments_visible"), summary.attachmentsVisible)
        assertEquals("$caseName reply_visible", expected.boolean("reply_visible"), summary.replyVisible)
        assertEquals("$caseName truncated", expected.str("preview_state") == "truncated", summary.truncated)
        assertTrue("$caseName final isOutbound", summary.isOutbound)
        expected["truncation"]?.takeIf { it !is JsonNull }?.jsonObject?.let { truncation ->
            assertEquals("$caseName truncation reason", truncation.str("reason"), summary.truncationReason)
            assertEquals("$caseName truncation original_runes", truncation.integer("original_runes"), summary.originalRunes)
        } ?: run {
            assertNull("$caseName truncation reason", summary.truncationReason)
            assertNull("$caseName truncation original_runes", summary.originalRunes)
        }
        assertEquals("$caseName shown_full_body", expected.boolean("shown_full_body"), shownFullBody)
        assertEquals("$caseName expanded", expected.boolean("expanded"), expanded)
        assertEquals("$caseName confirmed_full_body", expected.boolean("confirmed_full_body"), confirmedFullBody)
        assertEquals("$caseName decision", expected.str("decision"), decision)
        assertEquals("$caseName decision_entry", expected.str("decision_entry"), decisionEntry)
        assertEquals("$caseName send_mode", expected.str("send_mode"), sendMode)
        assertEquals("$caseName decisions_recorded", expected.integer("decisions_recorded"), decisionsRecorded)
        assertEquals("$caseName displayed_text", expected.str("displayed_text"), displayedText())
        assertEquals("$caseName submitted_text", expected.str("submitted_text"), approval.submittedText)
        assertEquals("$caseName applied_body", expected.str("applied_body"), appliedBody)
        assertEquals("$caseName applied_text_source", expected.str("applied_text_source"), appliedTextSource)
        assertEquals("$caseName hash_bound", expected.boolean("hash_bound"), hashBound)
        assertEquals("$caseName applied_revision", expected.str("applied_revision"), appliedRevision)
        assertEquals("$caseName submitted_revision", expected.str("submitted_revision"), approval.submittedRevision)
        assertEquals("$caseName truncation_notice state", expected.boolean("truncation_notice"), truncationNotice())
        val decided = decision != "none" || decisionsRecorded != 0
        assertEquals(
            "$caseName quick_allow_offered",
            expected.boolean("quick_allow_offered"),
            !decided && quickBlockReasons(shownFullBody).isEmpty(),
        )
        assertEquals(
            "$caseName direct_send_offered",
            expected.boolean("direct_send_offered"),
            !decided && directBlockReasons().isEmpty(),
        )
        assertEquals(
            "$caseName no_card_send_allowed",
            expected.boolean("no_card_send_allowed"),
            !decided && noCardBlockReasons().isEmpty(),
        )
        assertEquals(
            "$caseName autonomous_allowed",
            expected.boolean("autonomous_allowed"),
            !decided && autonomousBlockReasons().isEmpty(),
        )
        val expectedRefusals = expected.getValue("refusals").jsonArray.map {
            val obj = it.jsonObject
            obj.str("action") to obj.str("reason")
        }
        assertEquals("$caseName refusals", expectedRefusals, refusals)

        // Android AnswerBuilder must accept the full-card approval when the fixture approved after review.
        if (decision == "approve" && sendMode == "card" && decisionEntry in setOf("card", "open")) {
            val allowDraft = AnswerDraft(editedText = editedText)
            val allowed = AnswerBuilder.build(
                currentInteraction, AnswerAction.Allow, allowDraft, AnswerContext(entry = AnswerEntry.Conversation),
            )
            assertTrue("$caseName Android full-card Allow must be accepted after review", allowed.allowed)
            assertEquals(true, allowed.resolution?.allow)
        }
        // No approval path may exist for a missing canonical body; the full card fails closed too.
        if (previewState == "absent" && !currentInteraction.hasNonBlankEditableText) {
            assertNull("$caseName missing body must not apply", appliedBody)
            val failClosed = AnswerBuilder.build(
                currentInteraction,
                AnswerAction.Allow,
                AnswerDraft(editedText = editedText),
                AnswerContext(entry = AnswerEntry.Conversation),
            )
            assertFalse("$caseName missing canonical body must fail closed on full card", failClosed.allowed)
        }
    }

    private fun interactionOf(initial: JsonObject, caseName: String): Interaction {
        val channel = initial.str("channel")!!
        val previewState = initial.str("preview_state")!!
        val editable = initial.str("editable_text")
        val bodyText = initial.str("body_text")
        val bodyRunes = initial.integer("body_runes")!!
        val hasEditableText = !editable.isNullOrBlank()
        val canonicalText = when {
            hasEditableText -> editable
            !bodyText.isNullOrEmpty() -> bodyText
            else -> "body:$channel:$bodyRunes"
        }
        val target = initial["target"]?.takeIf { it !is JsonNull }?.jsonObject
        val mentions = stringsOf(initial["mentions"])
        val attachments = stringsOf(initial["attachments"])
        val replyPreview = initial["reply_preview"]?.takeIf { it !is JsonNull }?.jsonObject?.let {
            MessagePreviewReply(sender = it.str("sender"), text = it.str("text"))
        }
        val options = senderOptionsOf(initial)
        val defaultSender = initial.str("default_sender")
        val truncation = initial["truncation"]?.takeIf { it !is JsonNull }?.jsonObject
        val exposesPreview = previewState != "absent" || hasEditableText
        val preview = if (exposesPreview) MessagePreview(
            targetName = target?.str("name"),
            targetId = target?.str("id"),
            targetKind = target?.str("kind"),
            mentions = mentions,
            body = if (previewState == "absent") null else canonicalText,
            truncated = previewState == "truncated",
            channel = channel,
            replyPreview = replyPreview,
            attachments = attachments,
            editable = hasEditableText,
            originalRunes = truncation?.integer("original_runes"),
            truncationReason = truncation?.str("reason"),
        ) else null
        return Interaction(
            id = "fixture-$caseName",
            machineId = "hub",
            sessionId = "session",
            kind = "permission",
            toolName = if (channel == "mail_send") "mail_send" else "lark_send",
            summary = initial.str("summary"),
            editableText = editable,
            senderOptions = options.takeIf { it.isNotEmpty() },
            defaultSender = defaultSender,
            outwardWrite = initial.boolean("outward_write"),
            requiresReview = initial.boolean("requires_review") == true,
            messagePreview = preview,
        )
    }

    companion object {
        @JvmStatic
        @Parameterized.Parameters(name = "{0}")
        fun cases(): List<Array<Any>> {
            val cases = OutboundPreviewFixtureReader.cases()
            check(cases.isNotEmpty()) { "Outbound preview fixtures are required" }
            return cases.map { arrayOf<Any>(it.name, it) }
        }
    }
}

private fun previewSourceName(previewState: String, hasEditableText: Boolean): String =
    if (previewState != "absent" || hasEditableText) "canonical" else "summary"

private fun JsonObject.str(key: String): String? =
    (get(key) as? JsonPrimitive)?.takeIf { it.isString }?.contentOrNull

private fun JsonObject.integer(key: String): Int? =
    (get(key) as? JsonPrimitive)?.takeIf { !it.isString }?.intOrNull

private fun JsonObject.boolean(key: String): Boolean? =
    (get(key) as? JsonPrimitive)?.takeIf { !it.isString }?.booleanOrNull

private fun stringsOf(element: JsonElement?): List<String> =
    (element as? JsonArray)?.mapNotNull { (it as? JsonPrimitive)?.takeIf { p -> p.isString }?.content } ?: emptyList()

private fun senderOptionsOf(initial: JsonObject): List<SenderOption> {
    val array = initial["sender_options"] as? JsonArray ?: return emptyList()
    return array.mapNotNull { raw ->
        val obj = raw as? JsonObject ?: return@mapNotNull null
        val key = obj.str("key")?.takeIf(String::isNotBlank) ?: return@mapNotNull null
        val label = obj.str("label")?.takeIf(String::isNotBlank) ?: return@mapNotNull null
        SenderOption(
            key = key,
            label = label,
            identity = obj.str("identity").orEmpty(),
            disabled = obj.boolean("disabled") == true,
        )
    }
}
