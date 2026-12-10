package persona.core.contracts

import java.io.File
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.contracts.generated.UIPlacementInvalidation

class UIPlacementEventsTest {
    @Test fun decodesSharedInvalidationAndAuthenticatedHelloOwner() {
        val cases = File(System.getProperty("persona.repo.root"), "spec/fixtures/ui-placements/wire.json").readText()
        val case = JsonCodec.parseToJsonElement(cases).jsonObject.getValue("cases").jsonArray.single().jsonObject
        val payload = case.getValue("expected").jsonObject.getValue("invalidation").jsonObject
        val frame = JsonObject(payload + ("type" to JsonPrimitive("ui_placements_changed")))
        val event = ServerEvent.decode(frame) as UIPlacementsChangedEvent
        assertEquals(JsonCodec.decodeFromJsonElement(UIPlacementInvalidation.serializer(), payload), event.invalidation)
        assertEquals(frame, JsonCodec.encodeToJsonElement(ServerEventSerializer, event))

        val owner = payload.getValue("owner")
        val hello = ServerEvent.decode("""{"type":"hello","features":["ui_placements_v1"],"ui_placements_owner":$owner}""") as Hello
        assertEquals(listOf(UIPlacementsFeature), hello.features)
        assertEquals(event.invalidation.owner, hello.uiPlacementsOwner)
        assertNull((ServerEvent.decode("""{"type":"hello"}""") as Hello).uiPlacementsOwner)
        // A malformed optional placement identity must leave the ordinary hello usable.
        assertNull((ServerEvent.decode("""{"type":"hello","ui_placements_owner":"bad"}""") as Hello).uiPlacementsOwner)
    }
}
