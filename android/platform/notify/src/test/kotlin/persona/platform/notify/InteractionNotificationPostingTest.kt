package persona.platform.notify

import android.Manifest
import android.app.Application
import android.app.Notification
import android.app.NotificationManager
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.yield
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import persona.core.contracts.Interaction
import persona.core.contracts.InteractionEvent
import persona.core.contracts.InteractionResolvedEvent
import persona.core.contracts.JsonCodec
import persona.core.contracts.Machine
import persona.core.contracts.NotifyEvent
import persona.core.contracts.Question
import persona.core.contracts.QuestionOption
import persona.core.contracts.Session
import persona.core.contracts.SessionBot
import persona.core.contracts.Resolution
import persona.core.contracts.api.DeviceNotificationPreferences
import persona.core.contracts.api.InteractionCenter
import persona.core.contracts.api.SessionsRepository
import persona.core.contracts.inOrcaOnly
import persona.core.designsystem.PendingStatus
import persona.core.navigation.NotificationRoute

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class InteractionNotificationPostingTest {
    @Config(application = NotifyRestoreApplication::class)
    @Test fun aReplayAfterDismissalDoesNotPostAgainButAReplacementDoes() = runBlocking {
        val app = ApplicationProvider.getApplicationContext<NotifyRestoreApplication>()
        app.extensions = object : ExtensionNotificationEnvironment {
            override fun currentScope() = null
            override fun extensionUi(record: persona.core.contracts.api.ExtensionNotificationActionRecord) = null
        }
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow<List<Machine>>(emptyList())
            override val sessions = MutableStateFlow<List<Session>>(emptyList())
            override suspend fun refresh() = Unit
        }
        val preferences = object : NotificationPreferencesSource {
            override val preferences = MutableStateFlow<DeviceNotificationPreferences?>(DeviceNotificationPreferences(input = false))
            override suspend fun refreshPreferences() = preferences.value
        }
        val notifier = Notifier(app, sessions, preferences)
        val manager = app.getSystemService(NotificationManager::class.java)
        val ack = mutableListOf<String>()
        var input = true
        val group = "g1234abcd"
        val delivery = NotificationDelivery(RecordingCenter(), sessions, { false }, notifier::postInteraction,
            notifier::postNotify, notifier::retract, preferences::refreshPreferences, acknowledge = ack::add,
            groupPreferences = { namespace ->
                assertEquals(group, namespace)
                DeviceNotificationPreferences(input = input)
            }, postWithPreferences = notifier::postNotify)
        val first = NotifyEvent("alert", "", "", title = "Original", id = "alert", deliveryId = "first~$group")
        delivery.accept(first)
        val shown = manager.activeNotifications.single { it.tag == "alert:id:alert" }
        manager.cancel(shown.tag, shown.id)
        delivery.accept(first)
        assertTrue(manager.activeNotifications.none { it.tag == shown.tag })
        delivery.accept(first.copy(title = "Replacement", deliveryId = "second~$group"))
        input = false
        val muted = first.copy(title = "Muted", deliveryId = "third~$group")
        delivery.accept(muted)
        input = true
        delivery.accept(muted)
        assertEquals("Replacement", manager.activeNotifications.single { it.tag == shown.tag }
            .notification.extras.getCharSequence(Notification.EXTRA_TITLE))
        assertEquals(listOf("first", "first", "second", "third", "third").map { "$it~$group" }, ack)
    }

    // Only the request itself counts: a verifying / result notice reusing the tag is the answer's own and stays.
    @Test fun resultNoticesAreNotRequests() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow<List<Machine>>(emptyList())
            override val sessions = MutableStateFlow<List<Session>>(emptyList())
            override suspend fun refresh() = Unit
        }
        val preferences = object : NotificationPreferencesSource {
            override val preferences = MutableStateFlow<DeviceNotificationPreferences?>(DeviceNotificationPreferences())
            override suspend fun refreshPreferences() = preferences.value
        }
        val notifier = Notifier(app, sessions, preferences)
        val a = Interaction("a", machineId = "machine", sessionId = "session", kind = "permission")
        val b = Interaction("b", machineId = "machine", sessionId = "session", kind = "permission")
        notifier.postInteraction(a)
        notifier.postInteraction(b)
        notifier.pending("b", b.sessionKey, PendingStatus.Sending, null)
        assertEquals(setOf("a"), notifier.showingRequests())
        notifier.retract("a")
        assertEquals(emptySet<String>(), notifier.showingRequests())
    }

    /** The hub gives a waiting card's chat another title, or none any more: what is on the shade follows, and nobody is alerted. */
    @Test fun aNotificationOnTheShadeFollowsWhatItsCardIsCalled() = runBlocking {
        val app = ApplicationProvider.getApplicationContext<Application>()
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val row = Session("studio", "side", title = "Trip", bot = SessionBot("b-1", "Helper"))
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow<List<Machine>>(emptyList())
            // The list still has the name.
            override val sessions = MutableStateFlow(listOf(row))
            override suspend fun refresh() = Unit
        }
        val preferences = object : NotificationPreferencesSource {
            override val preferences = MutableStateFlow<DeviceNotificationPreferences?>(DeviceNotificationPreferences())
            override suspend fun refreshPreferences() = preferences.value
        }
        val notifier = Notifier(app, sessions, preferences)
        val manager = app.getSystemService(NotificationManager::class.java)
        fun ask(id: String, machine: String = "studio", title: String? = "Trip", bot: SessionBot? = row.bot) =
            Interaction(id, machineId = machine, sessionId = "side", sessionTitle = title, kind = "permission", createdAt = "2026-12-30T09:00:00Z", bot = bot)
        val asked = listOf(ask("shown"), ask("unsent"), ask("dismissed"), ask("anew"), ask("elsewhere", machine = "laptop"), ask("ordinary", bot = null))
        val pending = MutableStateFlow(asked)
        val following = launch(Dispatchers.Unconfined) { followRequestTitles(pending, notifier::retitle) }
        asked.forEach { notifier.postInteraction(it) }
        notifier.notSent("unsent", asked[1], row.key, assistant = null, createdAt = asked[1].createdAt)
        manager.cancel("interaction:dismissed", manager.activeNotifications.single { it.tag == "interaction:dismissed" }.id)
        fun notices() = manager.activeNotifications.associateBy({ it.tag.removePrefix("interaction:") }, { it.notification })
        fun titles() = notices().mapValues { it.value.extras.getCharSequence(Notification.EXTRA_TITLE).toString() }
        val before = notices()
        assertEquals(setOf("Trip"), titles().values.toSet())

        // Found after a reconnect, before the preferences are read again. "anew" was asked once more under its id: its notification is
        // another question's.
        preferences.preferences.value = null
        pending.value = asked.map { if (it.machineId == "laptop") it else it.copy(sessionTitle = null, createdAt = if (it.id == "anew") "2026-12-30T10:00:00Z" else it.createdAt) }
        assertEquals("a dismissed one stays gone", mapOf("shown" to "Helper", "unsent" to "Helper", "anew" to "Trip", "elsewhere" to "Trip", "ordinary" to "Trip"), titles())
        val after = notices().getValue("shown")
        assertEquals("as old as it was", before.getValue("shown").`when`, after.`when`)
        assertTrue("alerts nobody", after.flags and Notification.FLAG_ONLY_ALERT_ONCE != 0 && after.sound == null && after.groupAlertBehavior == Notification.GROUP_ALERT_SUMMARY)
        assertEquals("what it said about the tap stays", before.getValue("unsent").extras.getCharSequence(Notification.EXTRA_TEXT).toString(),
            notices().getValue("unsent").extras.getCharSequence(Notification.EXTRA_TEXT).toString())

        // Allowed again, or called something else.
        pending.value = asked.map { it.copy(sessionTitle = "Colors") }
        assertEquals("Colors", titles()["shown"])
        following.cancel()
    }

    /** Two paired hub groups: the primary one is selected in the app. What only a hub knows is asked through [ask]. */
    private class Groups(selected: DeviceNotificationPreferences?, var ask: suspend () -> DeviceNotificationPreferences?) : NotificationPreferencesSource {
        override val preferences = MutableStateFlow(selected)
        override suspend fun refreshPreferences() = preferences.value
        override suspend fun refreshPreferencesForGroup(namespace: String?) = if (namespace == null) preferences.value else ask()
    }
    private val hides = DeviceNotificationPreferences(lockDetails = false)
    private val shows = DeviceNotificationPreferences(lockDetails = true)
    private val app = ApplicationProvider.getApplicationContext<Application>()
    private fun notifier(groups: Groups): Notifier {
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        return Notifier(app, object : SessionsRepository {
            override val machines = MutableStateFlow<List<Machine>>(emptyList())
            override val sessions = MutableStateFlow<List<Session>>(emptyList())
            override suspend fun refresh() = Unit
        }, groups)
    }
    private fun asked(title: String?) = Interaction("q", machineId = "studio~g0a1b2c3d", sessionId = "side", sessionTitle = title, kind = "permission",
        createdAt = "2026-12-30T09:00:00Z", bot = SessionBot("b-1", "Helper"), canClarify = true)
    private fun shown() = app.getSystemService(NotificationManager::class.java).activeNotifications.single { it.tag == "interaction:q" }.notification
        .let { it.extras.getCharSequence(Notification.EXTRA_TITLE).toString() to (it.visibility == Notification.VISIBILITY_PUBLIC) }

    /** The old title goes at once, whatever the hub is about to say; details are on the lock screen only by that hub's own word. */
    @Test fun aNewTitleWaitsForNoHubAndShowsDetailsOnlyByItsOwnHubsWord() = runBlocking {
        for ((own, details) in listOf(hides to false, shows to true, null to false)) for (selected in listOf(shows, hides, shows.copy(input = false))) {
            val word = CompletableDeferred<DeviceNotificationPreferences?>()
            val notifier = notifier(Groups(selected) { word.await() })
            notifier.postInteraction(asked("Trip"), false, shows)
            assertEquals("Trip" to true, shown())
            val pending = MutableStateFlow(listOf(asked("Trip")))
            val following = launch(Dispatchers.Unconfined) { followRequestTitles(pending) { notifier.retitle(it) } }
            pending.value = listOf(asked("Paint"))
            assertEquals("$own, $selected", "Paint" to false, shown())
            // Taken back while the hub is still being asked about the change before.
            pending.value = listOf(asked(null))
            assertEquals("$own, $selected", "Helper" to false, shown())
            if (own == null) word.completeExceptionally(java.io.IOException("offline")) else word.complete(own)
            yield()
            assertEquals("$own, $selected", "Helper" to details, shown())
            following.cancel()
            notifier.retract("q")
        }
    }

    /** The two other ways a request comes back to the shade: its deadline moves, and a tap that did not reach the hub. */
    @Test fun aRequestThatComesBackIsDrawnByItsOwnHubsWord() = runBlocking {
        for ((own, details) in listOf(hides to false, shows to true, null to false)) {
            val groups = Groups(shows) { own ?: throw java.io.IOException("offline") }
            val notifier = notifier(groups)
            notifier.postInteraction(asked("Trip"), false, own ?: hides)
            val center = object : InteractionCenter {
                override val pending = MutableStateFlow(listOf(asked("Trip")))
                override suspend fun refresh() = Unit
                override suspend fun resolve(id: String, resolution: Resolution) = Unit
            }
            NotificationDelivery(center, object : SessionsRepository {
                override val machines = MutableStateFlow<List<Machine>>(emptyList())
                override val sessions = MutableStateFlow<List<Session>>(emptyList())
                override suspend fun refresh() = Unit
            }, { false }, notifier::postInteraction, { notifier.postNotify(it) }, { notifier.retract(it) }, showing = notifier::showingRequests,
                groupPreferences = groups::refreshPreferencesForGroup).accept(InteractionEvent(asked("Trip")))
            assertEquals("$own: another deadline", "Trip" to details, shown())
            // Without the hub there is only what is at hand, which is the other group's.
            notifier.notSent("q", asked("Trip"), asked("Trip").sessionKey, assistant = null, createdAt = asked("Trip").createdAt)
            assertEquals("$own: not sent", "Trip" to false, shown())
            notifier.retract("q")
        }
        // The selected group's own requests are drawn by its word, without asking.
        val home = asked("Trip").copy(machineId = "studio")
        for (selected in listOf(shows, hides)) {
            val notifier = notifier(Groups(selected) { error("Not this one's hub") })
            notifier.postInteraction(home)
            notifier.notSent("q", home, home.sessionKey, assistant = null, createdAt = home.createdAt)
            assertEquals("Trip" to selected.lockDetails, shown())
            notifier.retitle(listOf(home.copy(sessionTitle = "Paint")))
            assertEquals("Paint" to selected.lockDetails, shown())
            notifier.retract("q")
        }
    }

    /** Its bot is handled in Orca only from now on (#51008): no words, no buttons, no sound, and the request still waits. */
    @Test fun aRequestHandledInOrcaStaysOnTheShadeToReadOnly() = runBlocking {
        val notifier = notifier(Groups(shows) { shows })
        val question = asked(null).copy(kind = "question", canClarify = false, questions = listOf(Question("Which color?", options = listOf(QuestionOption("Blue"), QuestionOption("Green")))))
        val secret = asked(null).copy(id = "p", canClarify = false, summary = "rm -rf build")
        fun notice(id: String) = app.getSystemService(NotificationManager::class.java).activeNotifications.single { it.tag == "interaction:$id" }.notification
        fun words(id: String) = notice(id).extras.let { all -> all.keySet().joinToString { "${all.get(it)}" } } + notice(id).publicVersion?.extras
        val pending = MutableStateFlow(listOf(question, secret))
        val following = launch(Dispatchers.Unconfined) { followRequestTitles(pending) { notifier.retitle(it) { shows } } }
        pending.value.forEach { notifier.postInteraction(it, false, shows) }
        notifier.notSent("p", secret, secret.sessionKey, assistant = null, createdAt = secret.createdAt)
        assertEquals(listOf(2, 2), listOf("q", "p").map { notice(it).actions.size })
        assertTrue("it said so before", app.getString(R.string.notify_result_not_sent_detail) in words("p") && "Which color?" in words("q"))
        val posted = notice("q").`when`
        pending.value = pending.value.map { it.inOrcaOnly() }
        for (id in listOf("q", "p")) {
            assertEquals("a reply box and every button are gone", 0, notice(id).actions?.size ?: 0)
            assertTrue(words(id), "Orca" in words(id) && "Helper" in words(id))
            for (word in listOf("Which color?", "Blue", "rm -rf", app.getString(R.string.notify_result_not_sent_detail))) assertTrue("$id says $word", word !in words(id))
            assertTrue("alerts nobody", notice(id).sound == null && notice(id).groupAlertBehavior == Notification.GROUP_ALERT_SUMMARY)
        }
        assertEquals(posted, notice("q").`when`)
        assertEquals("still waiting", setOf("q", "p"), notifier.showingRequests())
        // Free again: as it was, in its place.
        pending.value = listOf(question, secret)
        assertEquals(listOf(2, 2), listOf("q", "p").map { notice(it).actions.size })
        // A button the phone still showed: the request comes back as it is now.
        notifier.inOrca("q", question, question.sessionKey, assistant = null, createdAt = question.createdAt)
        assertEquals(0, notice("q").actions?.size ?: 0)
        notifier.inOrca("cold", null, question.sessionKey, assistant = null, createdAt = question.createdAt)
        assertTrue(words("cold"), app.getString(R.string.notify_result_in_orca_detail) in words("cold"))
        following.cancel()
        listOf("q", "p", "cold").forEach { notifier.retract(it) }
    }

    @Test fun irreversibleQuestionPostsOnlyTheOpenAction() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow<List<Machine>>(emptyList())
            override val sessions = MutableStateFlow<List<Session>>(emptyList())
            override suspend fun refresh() = Unit
        }
        val preferences = object : NotificationPreferencesSource {
            override val preferences = MutableStateFlow<DeviceNotificationPreferences?>(DeviceNotificationPreferences())
            override suspend fun refreshPreferences() = preferences.value
        }
        val notifier = Notifier(app, sessions, preferences)
        val card = JsonCodec.decodeFromString(Interaction.serializer(), """
            {"id":"open-only","kind":"question","machine_id":"machine","session_id":"session",
             "reversible":false,"questions":[{"question":"Continue?","options":[{"label":"Continue"}]}]}
        """.trimIndent())
        fun postAndRead(request: Interaction): Notification {
            notifier.postInteraction(request)
            return app.getSystemService(NotificationManager::class.java).activeNotifications
                .single { it.tag == "interaction:${request.id}" }.notification
        }
        val openOnly = postAndRead(card)
        assertTrue(openOnly.actions.isNullOrEmpty())
        assertEquals(NotificationRoute.conversation("machine", "session", null, card.id).uri(),
            shadowOf(openOnly.contentIntent).savedIntent.data)
        for (reversible in listOf(null, true)) {
            assertEquals(listOf("Continue"), postAndRead(card.copy(reversible = reversible))
                .actions.map { it.title.toString() })
        }
    }

    @Test fun repostingAPreparedCardMovesItsTimeoutAndActionToTheCurrentDeadline() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow<List<Machine>>(emptyList())
            override val sessions = MutableStateFlow<List<Session>>(emptyList())
            override suspend fun refresh() = Unit
        }
        val preferences = object : NotificationPreferencesSource {
            override val preferences = MutableStateFlow<DeviceNotificationPreferences?>(DeviceNotificationPreferences())
            override suspend fun refreshPreferences() = preferences.value
        }
        val notifier = Notifier(app, sessions, preferences)
        fun prepared(deadline: java.time.Instant) = JsonCodec.decodeFromString<Interaction>(
            """{"id":"prepared","machine_id":"machine","session_id":"session","kind":"permission",""" +
                """"expires_at":"$deadline","can_clarify":true}""",
        )
        fun postAndRead(request: Interaction): Notification {
            notifier.postInteraction(request)
            return app.getSystemService(NotificationManager::class.java).activeNotifications
                .single { it.tag == "interaction:${request.id}" }.notification
        }
        val original = prepared(java.time.Instant.now().plusSeconds(60))
        val updated = prepared(java.time.Instant.now().plusSeconds(7_200)).copy(
            createdAt = "2026-01-02T03:04:05.000000002Z",
        )
        val first = postAndRead(original)
        val current = postAndRead(updated)
        assertTrue("the existing notification lives for the server's extended window",
            current.getTimeoutAfter() > first.getTimeoutAfter() + 1_800_000)
        val actionIntents = current.actions.orEmpty().map { shadowOf(it.actionIntent).savedIntent }
        assertEquals(listOf("deny", "allow"), actionIntents.map { it.getStringExtra(ActionReceiver.EXTRA_ACTION) })
        val allow = actionIntents.single { it.getStringExtra(ActionReceiver.EXTRA_ACTION) == "allow" }
        assertEquals(updated.expiresAt, allow.getStringExtra(ActionReceiver.EXTRA_EXPIRES_AT))
        assertEquals(updated.createdAt, allow.getStringExtra(ActionReceiver.EXTRA_CREATED_AT))
        assertEquals(setOf(updated.id), notifier.showingRequests())
    }

    @Test fun catchUpUsesTheOwningGroupPreferencesAndRecordsActualDelivery() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow<List<Machine>>(emptyList())
            override val sessions = MutableStateFlow<List<Session>>(emptyList())
            override suspend fun refresh() = Unit
        }
        val preferences = object : NotificationPreferencesSource {
            override val preferences = MutableStateFlow(DeviceNotificationPreferences(input = false, lockDetails = false))
            override suspend fun refreshPreferences() = preferences.value
        }
        val notifier = Notifier(app, sessions, preferences)
        val request = Interaction("catch-up", machineId = "machine", sessionId = "session", kind = "permission")
        notifier.postInteraction(request)
        notifier.postInteraction(request, false, null)
        assertTrue(notifier.showingRequests().isEmpty())

        notifier.postInteraction(request, false, DeviceNotificationPreferences(input = true, lockDetails = true))
        assertEquals(setOf(request.id), notifier.showingRequests())
        assertEquals(setOf(request.id), notifier.deliveredRequests())
        val shown = app.getSystemService(NotificationManager::class.java).activeNotifications
            .single { it.tag == "interaction:${request.id}" }.notification
        assertEquals(Notification.VISIBILITY_PUBLIC, shown.visibility)

        notifier.retract(request.id)
        assertTrue(notifier.deliveredRequests().isEmpty())
    }

    @Test fun aResolvedEventRetractsOnlyItsOwnOccurrence() = runBlocking {
        val app = ApplicationProvider.getApplicationContext<Application>()
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow<List<Machine>>(emptyList())
            override val sessions = MutableStateFlow<List<Session>>(emptyList())
            override suspend fun refresh() = Unit
        }
        val preferences = object : NotificationPreferencesSource {
            override val preferences = MutableStateFlow<DeviceNotificationPreferences?>(DeviceNotificationPreferences())
            override suspend fun refreshPreferences() = preferences.value
        }
        val notifier = Notifier(app, sessions, preferences)
        val original = Interaction("same", machineId = "machine", sessionId = "session", kind = "permission", createdAt = "2026-01-02T03:04:05.000000001Z")
        val replacement = original.copy(createdAt = "2026-01-02T03:04:05.000000002Z")
        notifier.postInteraction(replacement)
        val center = object : InteractionCenter {
            override val pending = MutableStateFlow(listOf(replacement))
            override suspend fun refresh() = Unit
            override suspend fun resolve(id: String, resolution: Resolution) = Unit
        }
        val delivery = NotificationDelivery(center, sessions, { false },
            { ix, _, _ -> notifier.postInteraction(ix) }, { notifier.postNotify(it) }, { id -> notifier.retract(id) },
            retractOccurrence = { id, occurrence -> notifier.retract(id, occurrence) })
        delivery.accept(InteractionResolvedEvent(original.id, createdAt = original.createdAt))
        assertEquals(setOf(replacement.id), notifier.showingRequests())
    }

    @Test fun expiredRetryDoesNotRetractItsReplacement() {
        val app = ApplicationProvider.getApplicationContext<Application>()
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        val sessions = object : SessionsRepository {
            override val machines = MutableStateFlow<List<Machine>>(emptyList())
            override val sessions = MutableStateFlow<List<Session>>(emptyList())
            override suspend fun refresh() = Unit
        }
        val preferences = object : NotificationPreferencesSource {
            override val preferences = MutableStateFlow<DeviceNotificationPreferences?>(DeviceNotificationPreferences())
            override suspend fun refreshPreferences() = preferences.value
        }
        val notifier = Notifier(app, sessions, preferences)
        val original = Interaction("same", machineId = "machine", sessionId = "session", kind = "permission",
            createdAt = "2026-01-02T03:04:05.000000001Z", expiresAt = "2020-01-01T00:00:00Z")
        val replacement = original.copy(createdAt = "2026-01-02T03:04:05.000000002Z", expiresAt = null)
        notifier.postInteraction(replacement)
        notifier.notSent(original.id, original, original.sessionKey, null, original.createdAt)
        assertEquals(setOf(replacement.id), notifier.showingRequests())
    }
}
