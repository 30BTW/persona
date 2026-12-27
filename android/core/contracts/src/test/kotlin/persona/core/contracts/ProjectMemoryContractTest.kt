package persona.core.contracts

import kotlinx.serialization.decodeFromString
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.api.*

class ProjectMemoryContractTest {
    @Test fun projectMemoryKindDecodesKnownValuesCaseInsensitivelyAndFallsBackToUnknown() {
        assertEquals(ProjectMemoryKind.Outcome, JsonCodec.decodeFromString<ProjectMemoryKind>("\"outcome\""))
        assertEquals(ProjectMemoryKind.Decision, JsonCodec.decodeFromString<ProjectMemoryKind>("\"decision\""))
        assertEquals(ProjectMemoryKind.Pitfall, JsonCodec.decodeFromString<ProjectMemoryKind>("\"pitfall\""))
        assertEquals(ProjectMemoryKind.Decision, JsonCodec.decodeFromString<ProjectMemoryKind>("\" DECISION \""))
        assertEquals(ProjectMemoryKind.Unknown, JsonCodec.decodeFromString<ProjectMemoryKind>("\"future_kind\""))
        assertEquals(ProjectMemoryKind.Unknown, JsonCodec.decodeFromString<ProjectMemoryKind>("123"))
    }

    @Test fun projectMemoryRetireStatusDecodesKnownValuesAndFallsBackToUnknown() {
        assertEquals(ProjectMemoryRetireStatus.Created, JsonCodec.decodeFromString<ProjectMemoryRetireStatus>("\"created\""))
        assertEquals(ProjectMemoryRetireStatus.Already, JsonCodec.decodeFromString<ProjectMemoryRetireStatus>("\"already\""))
        assertEquals(ProjectMemoryRetireStatus.Tombstone, JsonCodec.decodeFromString<ProjectMemoryRetireStatus>("\"tombstone\""))
        assertEquals(ProjectMemoryRetireStatus.Hidden, JsonCodec.decodeFromString<ProjectMemoryRetireStatus>("\"hidden\""))
        assertEquals(ProjectMemoryRetireStatus.Unknown, JsonCodec.decodeFromString<ProjectMemoryRetireStatus>("\"future_resolution\""))
        assertEquals(ProjectMemoryRetireStatus.Unknown, JsonCodec.decodeFromString<ProjectMemoryRetireStatus>("null"))
    }

    @Test fun projectMemoryListTolerantlyDecodesUnknownFieldsOptionalFieldsAndMalformedEntries() {
        val raw = """
            {
              "schema_version": 99,
              "records": [
                {
                  "id": "dec-1",
                  "type": "decision",
                  "text": "Keep retry backoff bounded.",
                  "recorded_at": "2026-12-27T06:00:00Z",
                  "source": "Release review",
                  "summary": "Short summary",
                  "future_nested": {"enabled": true}
                },
                null,
                "unexpected-string-item",
                42,
                {"id": "", "type": "outcome", "text": "Blank id should be skipped"},
                {"id": 1001, "type": "outcome", "text": "Numeric id should be skipped"},
                {"type": "pitfall", "text": "Missing id should be skipped"},
                {
                  "id": "exp-2",
                  "type": "future_experiment",
                  "text": "Unknown type maps safely to Unknown."
                },
                {
                  "id": "legacy:3/part",
                  "type": 999,
                  "text": "Non-string type still decodes safely.",
                  "recorded_at": ""
                }
              ]
            }
        """.trimIndent()

        val list = JsonCodec.decodeFromString<ProjectMemoryList>(raw)
        assertEquals(3, list.records.size)

        assertEquals("dec-1", list.records[0].id)
        assertEquals(ProjectMemoryKind.Decision, list.records[0].type)
        assertEquals("Keep retry backoff bounded.", list.records[0].text)
        assertEquals("2026-12-27T06:00:00Z", list.records[0].recordedAt)
        assertEquals("Release review", list.records[0].source)
        assertEquals("Short summary", list.records[0].summary)

        assertEquals("exp-2", list.records[1].id)
        assertEquals(ProjectMemoryKind.Unknown, list.records[1].type)
        assertEquals("Unknown type maps safely to Unknown.", list.records[1].text)
        assertNull(list.records[1].recordedAt)

        assertEquals("legacy:3/part", list.records[2].id)
        assertEquals(ProjectMemoryKind.Unknown, list.records[2].type)
        assertEquals("Non-string type still decodes safely.", list.records[2].text)
        assertNull(list.records[2].recordedAt)

        assertTrue(JsonCodec.decodeFromString<ProjectMemoryList>("""{"records": null}""").records.isEmpty())
        assertTrue(JsonCodec.decodeFromString<ProjectMemoryList>("""{}""").records.isEmpty())
    }

    @Test fun projectMemoryRetireResponseTolerantlyDecodesTombstoneNullAndUnknownStatus() {
        val createdRaw = """
            {
              "status": "created",
              "record": {
                "id": "memory-retired-a1b2c3d4",
                "type": "memory_retired",
                "supersedes_id": "pit-1",
                "reason": "Replaced by new deployment policy",
                "recorded_at": "2026-12-27T07:00:00Z",
                "links": ["https://example.com/runbook"],
                "turn": 4
              },
              "records": [
                {"id": "out-1", "type": "outcome", "text": "Release pipeline verified."}
              ]
            }
        """.trimIndent()
        val created = JsonCodec.decodeFromString<ProjectMemoryRetireResponse>(createdRaw)
        assertEquals(ProjectMemoryRetireStatus.Created, created.status)
        assertEquals("memory-retired-a1b2c3d4", created.record?.id)
        assertEquals("pit-1", created.record?.supersedesId)
        assertEquals("Replaced by new deployment policy", created.record?.reason)
        assertEquals("2026-12-27T07:00:00Z", created.record?.recordedAt)
        assertEquals(listOf("out-1"), created.records.map { it.id })

        val hiddenRaw = """
            {
              "status": "hidden",
              "record": null,
              "records": [null, {"id": "dec-2", "type": "decision", "text": "Newer decision"}]
            }
        """.trimIndent()
        val hidden = JsonCodec.decodeFromString<ProjectMemoryRetireResponse>(hiddenRaw)
        assertEquals(ProjectMemoryRetireStatus.Hidden, hidden.status)
        assertNull(hidden.record)
        assertEquals(listOf("dec-2"), hidden.records.map { it.id })

        val malformedRecordRaw = """
            {
              "status": "future_state",
              "record": "unexpected-shape",
              "records": []
            }
        """.trimIndent()
        val malformed = JsonCodec.decodeFromString<ProjectMemoryRetireResponse>(malformedRecordRaw)
        assertEquals(ProjectMemoryRetireStatus.Unknown, malformed.status)
        assertNull(malformed.record)
        assertTrue(malformed.records.isEmpty())

        assertFalse(ProjectMemoryRetireResult.Retired(ProjectMemoryRetireStatus.Created).alreadyRetired)
        assertTrue(ProjectMemoryRetireResult.Retired(ProjectMemoryRetireStatus.Already).alreadyRetired)
        assertTrue(ProjectMemoryRetireResult.Retired(ProjectMemoryRetireStatus.Tombstone).alreadyRetired)
        assertTrue(ProjectMemoryRetireResult.Retired(ProjectMemoryRetireStatus.Hidden).alreadyRetired)
    }
}
