package persona.core.hub

import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withContext
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.MockResponse
import org.junit.Assert.*
import org.junit.Test
import persona.core.contracts.HubScope
import persona.core.contracts.api.*
import persona.core.hub.ProtocolCompatibilityMockServer as MockWebServer

class ProjectMemoryHttpTest {
    @Test fun projectMemoryGetEncodesPathSegmentsAndTolerantlyDecodesRecords(): Unit = runBlocking {
        MockWebServer().use { server ->
            val repo = HttpKnowledgeRepository(HubScope("demo", "gen"), server.url("/").toString(), "tok", OkHttpClient(), { true })
            server.enqueue(
                MockResponse().setBody(
                    """
                    {
                      "records": [
                        {"id": "pit-1", "type": "pitfall", "text": "Avoid mutable shared cache.", "recorded_at": "2026-12-27T06:00:00Z"},
                        null,
                        {"id": "", "type": "outcome", "text": "Skip blank id"},
                        {"id": "dec-2", "type": "decision", "text": "Use typed contract enums.", "extra_field": 123},
                        {"id": "exp-3", "type": "experimental", "text": "Future memory kind."}
                      ]
                    }
                    """.trimIndent(),
                ),
            )

            val projectId = "proj/alpha:v2 beta?x=1#y%20z"
            val listed = repo.projectMemory(projectId)
            val req = server.takeRequest()
            assertEquals("GET", req.method)
            assertEquals("Bearer tok", req.getHeader("Authorization"))
            assertEquals(
                "/api/v1/kb/projects/proj%2Falpha%3Av2%20beta%3Fx%3D1%23y%2520z/memory",
                req.requestUrl?.encodedPath,
            )
            assertEquals(listOf("pit-1", "dec-2", "exp-3"), listed.records.map { it.id })
            assertEquals(ProjectMemoryKind.Pitfall, listed.records[0].type)
            assertEquals(ProjectMemoryKind.Decision, listed.records[1].type)
            assertEquals(ProjectMemoryKind.Unknown, listed.records[2].type)
        }
    }

    @Test fun projectMemoryGetPropagates404And403And5xxHubFailures(): Unit = runBlocking {
        MockWebServer().use { server ->
            val repo = HttpKnowledgeRepository(HubScope("demo", "gen"), server.url("/").toString(), "tok", OkHttpClient(), { true })

            server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"not found","code":"not_found"}"""))
            val notFound = runCatching { repo.projectMemory("weather") }.exceptionOrNull() as HubFailure
            assertEquals(404, notFound.status)
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(403).setBody("""{"error":"owner only","code":"forbidden"}"""))
            val forbidden = runCatching { repo.projectMemory("weather") }.exceptionOrNull() as HubFailure
            assertEquals(403, forbidden.status)
            assertEquals("forbidden", forbidden.code)
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(500).setBody("""{"error":"storage failure","code":"internal"}"""))
            val serverErr = runCatching { repo.projectMemory("weather") }.exceptionOrNull() as HubFailure
            assertEquals(500, serverErr.status)
            assertEquals("GET", server.takeRequest().method)
        }
    }

    @Test fun retireProjectMemoryEncodesLegacyColonAndSlashRecordIdsAndSendsReason(): Unit = runBlocking {
        MockWebServer().use { server ->
            val repo = HttpKnowledgeRepository(HubScope("demo", "gen"), server.url("/").toString(), "tok", OkHttpClient(), { true })
            server.enqueue(
                MockResponse().setBody(
                    """
                    {
                      "status": "created",
                      "record": {
                        "id": "memory-retired-01",
                        "supersedes_id": "m1:legacy-decision/part?q=1#f%25",
                        "reason": "Replaced by new spec"
                      },
                      "records": [
                        {"id": "out-2", "type": "outcome", "text": "Docs updated at https://example.com/docs."}
                      ]
                    }
                    """.trimIndent(),
                ),
            )

            val result = repo.retireProjectMemory(
                projectId = "proj/alpha:1",
                recordId = "m1:legacy-decision/part?q=1#f%25",
                reason = "Replaced by new spec",
            )
            val req = server.takeRequest()
            assertEquals("DELETE", req.method)
            assertEquals("Bearer tok", req.getHeader("Authorization"))
            assertEquals(
                "/api/v1/kb/projects/proj%2Falpha%3A1/memory/m1%3Alegacy-decision%2Fpart%3Fq%3D1%23f%2525",
                req.requestUrl?.encodedPath,
            )
            assertEquals("""{"reason":"Replaced by new spec"}""", req.body.readUtf8())
            assertTrue(result is ProjectMemoryRetireResult.Retired)
            val retired = result as ProjectMemoryRetireResult.Retired
            assertEquals(ProjectMemoryRetireStatus.Created, retired.status)
            assertFalse(retired.alreadyRetired)
            assertEquals("memory-retired-01", retired.record?.id)
            assertEquals(listOf("out-2"), retired.records.map { it.id })
        }
    }

    @Test fun retireProjectMemoryHandlesIdempotentStatuses404NotFoundAndErrorCodes(): Unit = runBlocking {
        MockWebServer().use { server ->
            val repo = HttpKnowledgeRepository(HubScope("demo", "gen"), server.url("/").toString(), "tok", OkHttpClient(), { true })

            for (status in listOf("already", "tombstone", "hidden")) {
                val recordJson = if (status == "hidden") "null" else """{"id":"tomb-1","supersedes_id":"pit-1"}"""
                server.enqueue(
                    MockResponse().setBody("""{"status":"$status","record":$recordJson,"records":[]}"""),
                )
                val outcome = repo.retireProjectMemory("weather", "pit-1", "")
                val req = server.takeRequest()
                assertEquals("""{"reason":""}""", req.body.readUtf8())
                assertTrue(outcome is ProjectMemoryRetireResult.Retired)
                assertTrue((outcome as ProjectMemoryRetireResult.Retired).alreadyRetired)
                assertTrue(outcome.records.isEmpty())
            }

            // 404 returns NotFound instead of throwing
            server.enqueue(MockResponse().setResponseCode(404).setBody("""{"error":"memory record gone","code":"not_found"}"""))
            val gone = repo.retireProjectMemory("weather", "pit-gone", "")
            assertTrue(gone is ProjectMemoryRetireResult.NotFound)
            assertEquals("memory record gone", (gone as ProjectMemoryRetireResult.NotFound).message)
            server.takeRequest()

            // 403 kb_read_only, 409 reference_only, 400 lesson id, 500 throw HubFailure
            server.enqueue(MockResponse().setResponseCode(403).setBody("""{"error":"read only","code":"kb_read_only"}"""))
            val readOnly = runCatching { repo.retireProjectMemory("weather", "pit-1", "") }.exceptionOrNull() as HubFailure
            assertEquals(403, readOnly.status)
            assertEquals("kb_read_only", readOnly.code)
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(409).setBody("""{"error":"reference project","code":"reference_only"}"""))
            val refOnly = runCatching { repo.retireProjectMemory("weather", "pit-1", "") }.exceptionOrNull() as HubFailure
            assertEquals(409, refOnly.status)
            assertEquals("reference_only", refOnly.code)
            server.takeRequest()

            server.enqueue(MockResponse().setResponseCode(500).setBody("""{"error":"write failed","code":"internal"}"""))
            val internal = runCatching { repo.retireProjectMemory("weather", "pit-1", "") }.exceptionOrNull() as HubFailure
            assertEquals(500, internal.status)
            assertEquals("DELETE", server.takeRequest().method)
        }
    }

    @Test fun projectMemoryRejectsBlankAndDotSegmentsAndPreservesManagerPin(): Unit = runBlocking {
        MockWebServer().use { server ->
            val repo = HttpKnowledgeRepository(HubScope("demo", "gen"), server.url("/").toString(), "tok", OkHttpClient(), { true })

            for (bad in listOf("", "   ", ".", "..")) {
                assertTrue(runCatching { repo.projectMemory(bad) }.exceptionOrNull() is IllegalArgumentException)
                assertTrue(runCatching { repo.retireProjectMemory(bad, "pit-1", "") }.exceptionOrNull() is IllegalArgumentException)
                assertTrue(runCatching { repo.retireProjectMemory("weather", bad, "") }.exceptionOrNull() is IllegalArgumentException)
            }
            assertEquals(0, server.requestCount)

            server.enqueue(MockResponse().setBody("""{"records":[]}"""))
            server.enqueue(MockResponse().setBody("""{"status":"created","record":{"id":"t1"},"records":[]}"""))
            val pin = ManagerPins.of(listOf(listOf("kb")), "m-work")!!
            withContext(pin) {
                repo.projectMemory("proj:1/a")
                repo.retireProjectMemory("proj:1/a", "rec:2/b", "done")
            }
            val getReq = server.takeRequest()
            assertEquals("/api/v1/kb/projects/proj%3A1%2Fa/memory", getReq.requestUrl?.encodedPath)
            assertEquals("m-work", getReq.requestUrl?.queryParameter("manager"))
            val delReq = server.takeRequest()
            assertEquals("/api/v1/kb/projects/proj%3A1%2Fa/memory/rec%3A2%2Fb", delReq.requestUrl?.encodedPath)
            assertEquals("m-work", delReq.requestUrl?.queryParameter("manager"))
        }
    }
}
