package persona.core.domain

import persona.core.contracts.JsonCodec
import java.io.File
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive

/**
 * Reads the shared U1 outbound-preview contract cases from `spec/fixtures/outbound-preview/u1/cases.json`.
 * Named directly rather than through [FixtureReader.read] because that directory also holds `schema.json`.
 */
object OutboundPreviewFixtureReader {
    data class Case(val name: String, val value: JsonObject)

    fun cases(): List<Case> {
        val root = System.getProperty("persona.repo.root")?.let(::File) ?: generateSequence(File(".").canonicalFile) { it.parentFile }
            .firstOrNull { File(it, ".git").exists() && File(it, "android").isDirectory }
            ?: error("Cannot locate the repository root; set persona.repo.root")
        val path = "spec/fixtures/outbound-preview/u1/cases.json"
        val file = File(root, path)
        check(file.isFile) { "Missing fixture file $path (under ${root.path})" }
        val fixture = JsonCodec.parseToJsonElement(file.readText()).jsonObject
        check(fixture.getValue("version").jsonPrimitive.int == 1) { "Unsupported fixture version: ${file.name}" }
        val cases = fixture.getValue("cases").jsonArray
        check(cases.isNotEmpty()) { "No cases in ${file.name}" }
        return cases.map { raw ->
            val value = raw.jsonObject
            Case(value.getValue("name").jsonPrimitive.content, value)
        }.also { list ->
            check(list.map { it.name }.distinct().size == list.size) { "Duplicate fixture case names" }
        }
    }
}
