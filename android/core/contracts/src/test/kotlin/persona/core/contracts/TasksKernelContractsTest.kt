package persona.core.contracts

import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.encodeToJsonElement
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.api.AssistantConfig
import persona.core.contracts.api.AssistantConfigUpdate
import persona.core.contracts.api.AssistantSnapshot
import persona.core.contracts.api.CoreTasksAccess
import persona.core.contracts.api.FieldUpdate
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.canSearchCoreTasks
import persona.core.contracts.api.coreTasksAccess
import persona.core.contracts.api.hasPersonalTodos

class TasksKernelContractsTest {
    @Test fun olderAssistantIsOffAndProfilePatchDistinguishesOptOutFromReset() {
        val old = JsonCodec.decodeFromString<AssistantConfig>("{}")
        assertNull(old.tasksKernel)
        assertFalse(old.tasksKernelEnabled)
        assertTrue(JsonCodec.decodeFromString<AssistantConfig>("""{"tasks_kernel":true}""").tasksKernelEnabled)
        assertFalse(JsonCodec.decodeFromString<AssistantConfig>("""{"tasks_kernel":false}""").tasksKernelEnabled)

        val off = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(tasksKernel = FieldUpdate.Set(false), expectedTasksKernel = true),
        ).jsonObject
        assertEquals(JsonPrimitive(false), off["tasks_kernel"])
        assertEquals(JsonPrimitive(true), off["expected_tasks_kernel"])

        val reset = JsonCodec.encodeToJsonElement(
            AssistantConfigUpdate(tasksKernel = FieldUpdate.Clear, expectedTasksKernel = false),
        ).jsonObject
        assertEquals(JsonNull, reset["tasks_kernel"])
        assertEquals(JsonPrimitive(false), reset["expected_tasks_kernel"])
        assertEquals(FieldUpdate.Clear, JsonCodec.decodeFromString<AssistantConfigUpdate>(reset.toString()).tasksKernel)
        assertFalse("tasks_kernel" in JsonCodec.encodeToJsonElement(AssistantConfigUpdate(timelineHighlights = false)).jsonObject)
    }

    @Test fun onlyTheSelectedOnlineManagerAdvertisesAccess() {
        val roster = JsonCodec.decodeFromString<ManagerRoster>(
            """{"default":"assistant","managers":[
                {"id":"assistant","online":true,"tasks_contracts_v1":true,"tasks_write_routes_v1":true,
                 "tasks_search_v1":true,"module_features":["modules","module.personal-todos"]},
                {"id":"work","online":true,"tasks_contracts_v1":true,"module_features":["modules"]},
                {"id":"old","online":true},
                {"id":"offline","online":false}
            ]}""",
        )
        fun access(id: String, enabled: Boolean? = true) =
            AssistantSnapshot(managerId = id, tasksKernel = enabled).coreTasksAccess(roster)

        assertEquals(CoreTasksAccess.ReadWrite, access("assistant"))
        assertEquals(CoreTasksAccess.ReadOnly, access("work"))
        assertEquals(CoreTasksAccess.Unavailable, access("old"))
        assertEquals(CoreTasksAccess.Offline, access("offline"))
        assertEquals(CoreTasksAccess.Unavailable, access("assistant", false))
        assertEquals(CoreTasksAccess.Unavailable, access("assistant", null))
        assertTrue(roster.managers[0].canSearchCoreTasks)
        assertTrue(roster.managers[0].hasPersonalTodos)
        assertFalse(roster.managers[1].canSearchCoreTasks)
        assertFalse(roster.managers[1].hasPersonalTodos)
    }
}
